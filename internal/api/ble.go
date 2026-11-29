package api

import (
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/stream"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// MaxBLEScan is the longest scan a caller may ask for.
const MaxBLEScan = 30 * time.Second

func (s *Server) bleRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/ble/scan", s.bleScan)
	p := "/api/v1/targets/{target}/ble"
	mux.HandleFunc("GET "+p, s.bleStatus)
	mux.HandleFunc("POST "+p+"/connect", s.bleConnect)
	mux.HandleFunc("POST "+p+"/disconnect", s.bleDisconnect)
	mux.HandleFunc("GET "+p+"/read", s.bleRead)
	mux.HandleFunc("POST "+p+"/write", s.bleWrite)
	mux.HandleFunc("POST "+p+"/subscribe", s.bleSubscribe)
	mux.HandleFunc("GET "+p+"/notifications", s.bleNotifications)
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

// bleScan lists what advertises near the bench. Any token may scan: it
// changes nothing.
func (s *Server) bleScan(w http.ResponseWriter, r *http.Request) {
	if s.BLEScan == nil {
		writeErr(w, errors.New("Bluetooth is not available on this bench"))
		return
	}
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
	if name := q.Get("target"); name != "" {
		if _, err := s.Registry.Get(name); err != nil {
			writeErr(w, err)
			return
		}
	}
	found, err := s.BLEScan(r.Context(), d, q.Get("name"), q.Get("target"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, found)
}

// BLEInfo is the Bluetooth LE link of a device with its services, when
// connected.
type BLEInfo struct {
	target.BLEStatus
	Services []target.BLEService `json:"services,omitempty"`
}

func (s *Server) bleDone(w http.ResponseWriter, t *target.Target, err error) {
	if err == nil {
		var st target.BLEStatus
		if st, err = t.BLEStatus(); err == nil {
			info := BLEInfo{BLEStatus: st}
			info.Services, _ = t.BLEServices()
			writeJSON(w, http.StatusOK, info)
			return
		}
	}
	writeErr(w, err)
}

func (s *Server) bleStatus(w http.ResponseWriter, r *http.Request) {
	t, err := s.target(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	s.bleDone(w, t, nil)
}

func (s *Server) bleConnect(w http.ResponseWriter, r *http.Request) {
	t, err := s.target(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	_, err = t.BLEConnect(r.Context(), actor(r))
	s.bleDone(w, t, err)
}

func (s *Server) bleDisconnect(w http.ResponseWriter, r *http.Request) {
	t, err := s.target(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	s.bleDone(w, t, t.BLEDisconnect(r.Context(), actor(r)))
}

func (s *Server) bleRead(w http.ResponseWriter, r *http.Request) {
	t, err := s.target(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	q := r.URL.Query()
	if q.Get("characteristic") == "" {
		writeErr(w, errors.New("give the characteristic as ?characteristic=2a19"))
		return
	}
	b, err := t.BLERead(r.Context(), q.Get("service"), q.Get("characteristic"))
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
	t, err := s.target(r)
	if err != nil {
		writeErr(w, err)
		return
	}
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
	st, _ := t.BLEStatus()
	if err := t.BLEWrite(r.Context(), actor(r), req.Service, req.Characteristic, data, req.NoResponse); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "written": len(data), "next": st.Next})
}

func (s *Server) bleSubscribe(w http.ResponseWriter, r *http.Request) {
	t, err := s.target(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var req struct {
		Characteristic string `json:"characteristic"`
		Service        string `json:"service,omitempty"`
		Off            bool   `json:"off,omitempty"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	s.bleDone(w, t, t.BLESubscribe(r.Context(), actor(r), req.Service, req.Characteristic, !req.Off))
}

func (s *Server) bleNotifications(w http.ResponseWriter, r *http.Request) {
	t, err := s.target(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	q := r.URL.Query()
	var since int64
	if v := q.Get("since"); v != "" {
		if since, err = strconv.ParseInt(v, 10, 64); err != nil {
			writeErr(w, errors.New("since must be a sequence number"))
			return
		}
	}
	var wait time.Duration
	if v := q.Get("timeout_ms"); v != "" {
		ms, err := strconv.Atoi(v)
		if err != nil || ms < 0 {
			writeErr(w, errors.New("timeout_ms must be a number of milliseconds"))
			return
		}
		if ms > 0 {
			wait = target.ClampWait(ms)
		}
	}
	page, err := t.BLENotifications(r.Context(), since, wait)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}
