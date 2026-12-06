package api

import (
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/bluetooth"
	"github.com/lyx10101010/embedded-benchhub/internal/stream"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// MaxBLEScan is the longest scan a caller may ask for.
const MaxBLEScan = bluetooth.MaxScan

// ErrNoBluetooth refuses a caller of another hub: the bench's Bluetooth
// adapter is for this hub's owner and agents only. It is an access error
// (target.ErrForbidden).
var ErrNoBluetooth error = noBluetooth{}

type noBluetooth struct{}

func (noBluetooth) Error() string {
	return "the Bluetooth adapter of this hub is for its own owner and agents only"
}

func (noBluetooth) Unwrap() error { return target.ErrForbidden }

// The Bluetooth endpoints are the bench's, not a device's: any device in
// range may be connected to. So they are for this hub's own owner and
// agents only, and agents also need the owner's leave, as for the MCP
// tools.
// Without Bluetooth on this system they answer ble_unsupported.
func (s *Server) bleRoutes(mux router) {
	handle := func(pattern string, h http.HandlerFunc) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case !principal(r).MayUseBLE():
				writeErr(w, ErrNoBluetooth)
			case s.Bluetooth == nil:
				writeErr(w, bluetooth.ErrUnsupported)
			case s.agentMayUse(w, r, groupBLE):
				h(w, r)
			}
		})
	}
	handle("GET /api/v1/ble/scan", s.bleScan)
	handle("GET /api/v1/ble/connections", s.bleConnections)
	handle("GET /api/v1/ble/events", s.bleEvents)
	handle("POST /api/v1/ble/connect", s.bleConnect)
	p := "/api/v1/ble/devices/{address}"
	handle("GET "+p, s.bleStatus)
	handle("POST "+p+"/disconnect", s.bleDisconnect)
	handle("GET "+p+"/read", s.bleRead)
	handle("POST "+p+"/write", s.bleWrite)
	handle("POST "+p+"/subscribe", s.bleSubscribe)
	handle("GET "+p+"/notifications", s.bleNotifications)
}

// BLEValue is a characteristic value for a reader: hex always, text when
// it is printable.
func BLEValue(b []byte) map[string]any {
	out := map[string]any{"length": len(b), "hex": hex.EncodeToString(b)}
	if len(b) > 0 && isPrintable(string(b)) {
		out["text"] = string(b)
	}
	return out
}

func isPrintable(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == '�' {
			return false
		}
	}
	return true
}

// BLEData decodes the value of a write given as hex or as text.
func BLEData(hexValue, textValue string) ([]byte, error) {
	switch {
	case hexValue != "" && textValue != "":
		return nil, errors.New("give the value as hex or as text, not both")
	case hexValue != "":
		clean := strings.NewReplacer(" ", "", ":", "", "0x", "", ",", "").Replace(hexValue)
		b, err := hex.DecodeString(clean)
		if err != nil {
			return nil, errors.New("hex must be hex bytes, for example \"01ff\"")
		}
		return b, nil
	case textValue != "":
		return stream.DecodeEscapes(textValue)
	}
	return nil, errors.New("give the value to write as hex or as text")
}

// bleScan lists what advertises near the bench.
func (s *Server) bleScan(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var d time.Duration
	if v := q.Get("seconds"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || time.Duration(n)*time.Second > MaxBLEScan {
			writeErr(w, errors.New("seconds must be 1 to 30"))
			return
		}
		d = time.Duration(n) * time.Second
	}
	found, err := s.Bluetooth.Scan(r.Context(), actor(r), d, q.Get("name"), q.Get("service"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, found)
}

func (s *Server) bleConnections(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.Bluetooth.Connections())
}

// bleEvents returns the Bluetooth activity after ?since=, waiting up to
// ?timeout_ms= for the next when there is none.
func (s *Server) bleEvents(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var since int64
	if v := q.Get("since"); v != "" {
		var err error
		if since, err = strconv.ParseInt(v, 10, 64); err != nil {
			writeErr(w, errors.New("since must be a sequence number"))
			return
		}
	}
	wait, err := waitParam(q.Get("timeout_ms"))
	if err != nil {
		writeErr(w, err)
		return
	}
	events, more := s.Bluetooth.Events().Since(since)
	if len(events) == 0 && wait > 0 {
		t := time.NewTimer(wait)
		defer t.Stop()
		select {
		case <-more:
			events, _ = s.Bluetooth.Events().Since(since)
		case <-t.C:
		case <-r.Context().Done():
		}
	}
	if events == nil {
		events = []target.Event{}
	}
	writeJSON(w, http.StatusOK, events)
}

func waitParam(v string) (time.Duration, error) {
	if v == "" {
		return 0, nil
	}
	ms, err := strconv.Atoi(v)
	if err != nil || ms < 0 {
		return 0, errors.New("timeout_ms must be a number of milliseconds")
	}
	if ms == 0 {
		return 0, nil
	}
	return target.ClampWait(ms), nil
}

func (s *Server) bleConnect(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Address string `json:"address"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	if _, err := s.Bluetooth.Connect(r.Context(), actor(r), req.Address); err != nil {
		writeErr(w, err)
		return
	}
	s.bleDone(w, r, req.Address)
}

// bleDone answers with the connection to address and its services.
func (s *Server) bleDone(w http.ResponseWriter, r *http.Request, address string) {
	st, err := s.Bluetooth.Status(actor(r), address)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) bleStatus(w http.ResponseWriter, r *http.Request) {
	s.bleDone(w, r, r.PathValue("address"))
}

func (s *Server) bleDisconnect(w http.ResponseWriter, r *http.Request) {
	if err := s.Bluetooth.Disconnect(actor(r), r.PathValue("address")); err != nil {
		writeErr(w, err)
		return
	}
	s.bleDone(w, r, r.PathValue("address"))
}

func (s *Server) bleRead(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("characteristic") == "" {
		writeErr(w, errors.New("give the characteristic as ?characteristic=2a19"))
		return
	}
	b, err := s.Bluetooth.Read(r.Context(), actor(r), r.PathValue("address"), q.Get("service"), q.Get("characteristic"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, BLEValue(b))
}

// BLEWriteRequest is the body of the Bluetooth write endpoint.
type BLEWriteRequest struct {
	Characteristic string `json:"characteristic"`
	Service        string `json:"service,omitempty"`
	// Hex or Text is the value.
	Hex        string `json:"hex,omitempty"`
	Text       string `json:"text,omitempty"`
	NoResponse bool   `json:"no_response,omitempty"`
}

func (s *Server) bleWrite(w http.ResponseWriter, r *http.Request) {
	var req BLEWriteRequest
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	data, err := BLEData(req.Hex, req.Text)
	if err != nil {
		writeErr(w, err)
		return
	}
	address := r.PathValue("address")
	st, err := s.Bluetooth.Status(actor(r), address)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := s.Bluetooth.Write(r.Context(), actor(r), address, req.Service, req.Characteristic, data, req.NoResponse); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "written": len(data), "next": st.Next})
}

func (s *Server) bleSubscribe(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Characteristic string `json:"characteristic"`
		Service        string `json:"service,omitempty"`
		Off            bool   `json:"off,omitempty"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	address := r.PathValue("address")
	if err := s.Bluetooth.Subscribe(r.Context(), actor(r), address, req.Service, req.Characteristic, !req.Off); err != nil {
		writeErr(w, err)
		return
	}
	s.bleDone(w, r, address)
}

func (s *Server) bleNotifications(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var since int64
	if v := q.Get("since"); v != "" {
		var err error
		if since, err = strconv.ParseInt(v, 10, 64); err != nil {
			writeErr(w, errors.New("since must be a sequence number"))
			return
		}
	}
	wait, err := waitParam(q.Get("timeout_ms"))
	if err != nil {
		writeErr(w, err)
		return
	}
	idle, err := waitParam(q.Get("idle_ms"))
	if err != nil {
		writeErr(w, errors.New("idle_ms must be a number of milliseconds"))
		return
	}
	page, err := s.Bluetooth.Notifications(r.Context(), actor(r), r.PathValue("address"), since, wait, idle)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}
