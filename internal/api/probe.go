package api

import (
	"cmp"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/lyx10101010/embedded-benchhub/internal/target"
	"github.com/lyx10101010/embedded-benchhub/internal/update"
	"github.com/lyx10101010/embedded-benchhub/internal/uploads"
)

// Addr is a memory address in JSON: a number, or a string such as
// "0x20000000".
type Addr uint64

// UnmarshalJSON accepts numbers and strings.
func (a *Addr) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		var n uint64
		if err := json.Unmarshal(b, &n); err != nil {
			return errors.New("address must be a number or a string like \"0x20000000\"")
		}
		*a = Addr(n)
		return nil
	}
	v, err := ParseAddr(s)
	*a = Addr(v)
	return err
}

// ParseAddr parses "0x20000000", "536870912" or "0o..." forms.
func ParseAddr(s string) (uint64, error) {
	v, err := strconv.ParseUint(strings.TrimSpace(strings.ReplaceAll(s, "_", "")), 0, 64)
	if err != nil {
		return 0, fmt.Errorf("bad address %q", s)
	}
	return v, nil
}

// HexDump formats memory the way hexdump -C does.
func HexDump(addr uint64, b []byte) string {
	var sb strings.Builder
	for off := 0; off < len(b); off += 16 {
		line := b[off:min(off+16, len(b))]
		fmt.Fprintf(&sb, "%08x  ", addr+uint64(off))
		for i := 0; i < 16; i++ {
			if i < len(line) {
				fmt.Fprintf(&sb, "%02x ", line[i])
			} else {
				sb.WriteString("   ")
			}
			if i == 7 {
				sb.WriteByte(' ')
			}
		}
		sb.WriteString(" |")
		for _, c := range line {
			if c < 0x20 || c > 0x7e {
				c = '.'
			}
			sb.WriteByte(c)
		}
		sb.WriteString("|\n")
	}
	return sb.String()
}

func (s *Server) probeRoutes(mux router) {
	p := "/api/v1/targets/{target}/probe"
	mux.HandleFunc("GET "+p, s.probeStatus)
	mux.HandleFunc("POST "+p+"/files", s.probeUpload)
	mux.HandleFunc("POST "+p+"/flash", s.probeFlash)
	mux.HandleFunc("POST "+p+"/erase", s.probeErase)
	mux.HandleFunc("POST "+p+"/reset", s.probeReset)
	mux.HandleFunc("POST "+p+"/halt", s.probeHalt)
	mux.HandleFunc("POST "+p+"/go", s.probeGo)
	mux.HandleFunc("GET "+p+"/memory", s.probeReadMemory)
	mux.HandleFunc("POST "+p+"/memory", s.probeWriteMemory)
	mux.HandleFunc("GET "+p+"/registers", s.probeRegisters)
	mux.HandleFunc("POST "+p+"/registers", s.probeWriteRegister)
	mux.HandleFunc("POST "+p+"/monitor", s.probeMonitor)
	mux.HandleFunc("GET "+p+"/log", s.probeLog)
	// The same operations on one core of a probe that reaches several,
	// as a path: an older hub answers an unknown path with 404 instead of
	// ignoring a parameter and acting on its main core. Uploads are the
	// probe's, not a core's.
	c := p + "/cores/{core}"
	mux.HandleFunc("GET "+c, s.probeCoreStatus)
	mux.HandleFunc("POST "+c+"/flash", s.probeFlash)
	mux.HandleFunc("POST "+c+"/erase", s.probeErase)
	mux.HandleFunc("POST "+c+"/reset", s.probeReset)
	mux.HandleFunc("POST "+c+"/halt", s.probeHalt)
	mux.HandleFunc("POST "+c+"/go", s.probeGo)
	mux.HandleFunc("GET "+c+"/memory", s.probeReadMemory)
	mux.HandleFunc("POST "+c+"/memory", s.probeWriteMemory)
	mux.HandleFunc("GET "+c+"/registers", s.probeRegisters)
	mux.HandleFunc("POST "+c+"/registers", s.probeWriteRegister)
	mux.HandleFunc("POST "+c+"/monitor", s.probeMonitor)
	mux.HandleFunc("GET "+c+"/log", s.probeLog)
}

// coreOf is the core a probe route names; "" on the routes of the main
// core.
func coreOf(r *http.Request) string { return r.PathValue("core") }

// firstCoresRelease is the first release with the core routes. A hub that
// is older does not know them, so it may have forwarded an agent's flash
// on a core without applying its owner's flash setting.
const firstCoresRelease = "0.11.0"

// staleHub refuses an agent of a hub too old to apply its flash setting
// to the core routes.
type staleHub struct{ hub string }

func (e staleHub) Error() string {
	return fmt.Sprintf("hub %s is too old to apply its flash setting to cores; update it", e.hub)
}

func (e staleHub) Unwrap() error { return ErrToolOff }

// originChecksCores refuses an agent of another hub on a core's flash or
// erase route unless its hub is new enough to have applied its owner's
// flash setting (agentGroup) before forwarding it. The hub's announced
// tool groups cannot tell: a hub without a probe of its own does not
// announce flashing even when its owner lets agents flash.
func (s *Server) originChecksCores(w http.ResponseWriter, r *http.Request) bool {
	a := actor(r)
	if coreOf(r) == "" || a.Kind != target.KindAgent || a.OriginID == "" {
		return true
	}
	if s.Remote != nil {
		for _, h := range s.Remote.Hubs() {
			if h.ID == a.OriginID && update.AtLeast(h.Version, firstCoresRelease) {
				return true
			}
		}
	}
	writeErr(w, staleHub{cmp.Or(a.Origin, a.OriginID)})
	return false
}

func (s *Server) probeCoreStatus(w http.ResponseWriter, r *http.Request) {
	t, ok := s.probeTarget(w, r)
	if !ok {
		return
	}
	st, err := t.ProbeCoreStatus(actor(r), coreOf(r))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) probeMonitor(w http.ResponseWriter, r *http.Request) {
	t, ok := s.probeTarget(w, r)
	if !ok {
		return
	}
	var req struct {
		Command string `json:"command"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	if strings.TrimSpace(req.Command) == "" {
		writeErr(w, errors.New("give the command, for example {\"command\": \"regs\"}"))
		return
	}
	out, err := t.ProbeMonitor(r.Context(), actor(r), coreOf(r), req.Command)
	if err != nil {
		status, body := Classify(err)
		body.Partial = out
		writeJSON(w, status, body)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"output": out})
}

func (s *Server) probeLog(w http.ResponseWriter, r *http.Request) {
	t, ok := s.probeTarget(w, r)
	if !ok {
		return
	}
	log, err := t.ProbeLog(actor(r), coreOf(r))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"log": log})
}

func (s *Server) probeTarget(w http.ResponseWriter, r *http.Request) (*target.Target, bool) {
	t, err := s.target(r)
	if err != nil {
		writeErr(w, err)
		return nil, false
	}
	// An unknown core is refused before anything else happens.
	if err := t.CheckProbeCore(coreOf(r)); err != nil {
		writeErr(w, err)
		return nil, false
	}
	return t, true
}

func (s *Server) probeStatus(w http.ResponseWriter, r *http.Request) {
	t, ok := s.probeTarget(w, r)
	if !ok {
		return
	}
	if err := t.MayRead(actor(r), ""); err != nil {
		writeErr(w, err)
		return
	}
	p, _ := t.Probe()
	writeJSON(w, http.StatusOK, p.Status())
}

func (s *Server) probeUpload(w http.ResponseWriter, r *http.Request) {
	t, ok := s.probeTarget(w, r)
	if !ok {
		return
	}
	// A firmware file is only good for the probe, which acts on the whole
	// board.
	if t.Level(actor(r), "") < target.LevelOperate {
		writeErr(w, fmt.Errorf("%w: you need operate access to the board to flash it", target.ErrForbidden))
		return
	}
	if s.Uploads == nil {
		writeErr(w, errors.New("uploads are not available"))
		return
	}
	name := r.URL.Query().Get("name")
	if name == "" {
		writeErr(w, errors.New("give the file name as ?name=firmware.hex"))
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, uploads.MaxSize+1)
	f, err := s.Uploads.Save(name, r.Body)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, f)
}

// FlashRequest is the body of the flash endpoint.
type FlashRequest struct {
	FileID string `json:"file_id"`
	// Address is the load address of a raw .bin file, which needs one.
	Address *Addr `json:"address,omitempty"`
}

func (s *Server) probeFlash(w http.ResponseWriter, r *http.Request) {
	t, ok := s.probeTarget(w, r)
	if !ok {
		return
	}
	if !s.agentMayUse(w, r, groupFlash) || !s.originChecksCores(w, r) {
		return
	}
	var req FlashRequest
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	if s.Uploads == nil {
		writeErr(w, errors.New("uploads are not available"))
		return
	}
	f, err := s.Uploads.Get(req.FileID)
	if err != nil {
		writeErr(w, notFound{err})
		return
	}
	var addr *uint64
	if req.Address != nil {
		v := uint64(*req.Address)
		addr = &v
	}
	log, err := t.ProbeFlash(r.Context(), actor(r), coreOf(r), f.Path, addr, f.Name)
	if err != nil {
		status, body := Classify(err)
		body.Partial = log
		writeJSON(w, status, body)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "file": f, "log": log})
}

func (s *Server) probeErase(w http.ResponseWriter, r *http.Request) {
	t, ok := s.probeTarget(w, r)
	if !ok {
		return
	}
	if !s.agentMayUse(w, r, groupFlash) || !s.originChecksCores(w, r) {
		return
	}
	log, err := t.ProbeErase(r.Context(), actor(r), coreOf(r))
	if err != nil {
		status, body := Classify(err)
		body.Partial = log
		writeJSON(w, status, body)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "log": log})
}

func (s *Server) probeReset(w http.ResponseWriter, r *http.Request) {
	t, ok := s.probeTarget(w, r)
	if !ok {
		return
	}
	var req struct {
		Halt bool `json:"halt"`
	}
	if r.ContentLength != 0 {
		if err := decode(r, &req); err != nil {
			writeErr(w, err)
			return
		}
	}
	s.probeDone(w, r, t, t.ProbeReset(r.Context(), actor(r), coreOf(r), req.Halt))
}

func (s *Server) probeHalt(w http.ResponseWriter, r *http.Request) {
	if t, ok := s.probeTarget(w, r); ok {
		s.probeDone(w, r, t, t.ProbeHalt(r.Context(), actor(r), coreOf(r)))
	}
}

func (s *Server) probeGo(w http.ResponseWriter, r *http.Request) {
	if t, ok := s.probeTarget(w, r); ok {
		s.probeDone(w, r, t, t.ProbeGo(r.Context(), actor(r), coreOf(r)))
	}
}

// probeDone answers a run-control route with the probe's status, or the
// core's on a core route.
func (s *Server) probeDone(w http.ResponseWriter, r *http.Request, t *target.Target, err error) {
	if err != nil {
		writeErr(w, err)
		return
	}
	if core := coreOf(r); core != "" {
		st, err := t.ProbeCoreStatus(actor(r), core)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, st)
		return
	}
	p, _ := t.Probe()
	writeJSON(w, http.StatusOK, p.Status())
}

// MemoryReply is the result of a memory read.
type MemoryReply struct {
	Address string `json:"address"`
	Length  int    `json:"length"`
	Hex     string `json:"hex"`
	Dump    string `json:"dump"`
}

func (s *Server) probeReadMemory(w http.ResponseWriter, r *http.Request) {
	t, ok := s.probeTarget(w, r)
	if !ok {
		return
	}
	addr, err := ParseAddr(r.URL.Query().Get("address"))
	if err != nil {
		writeErr(w, err)
		return
	}
	n, err := strconv.Atoi(r.URL.Query().Get("length"))
	if err != nil {
		writeErr(w, errors.New("length must be a number of bytes"))
		return
	}
	b, err := t.ProbeReadMemory(r.Context(), actor(r), coreOf(r), addr, n)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, MemoryReply{Address: fmt.Sprintf("0x%08x", addr), Length: len(b), Hex: hex.EncodeToString(b), Dump: HexDump(addr, b)})
}

func (s *Server) probeWriteMemory(w http.ResponseWriter, r *http.Request) {
	t, ok := s.probeTarget(w, r)
	if !ok {
		return
	}
	var req struct {
		Address Addr   `json:"address"`
		Data    string `json:"data"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	b, err := hex.DecodeString(strings.ReplaceAll(req.Data, " ", ""))
	if err != nil {
		writeErr(w, errors.New("data must be hex bytes, for example \"deadbeef\""))
		return
	}
	if err := t.ProbeWriteMemory(r.Context(), actor(r), coreOf(r), uint64(req.Address), b); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "written": len(b)})
}

func (s *Server) probeRegisters(w http.ResponseWriter, r *http.Request) {
	t, ok := s.probeTarget(w, r)
	if !ok {
		return
	}
	regs, err := t.ProbeRegisters(r.Context(), actor(r), coreOf(r))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, regs)
}

func (s *Server) probeWriteRegister(w http.ResponseWriter, r *http.Request) {
	t, ok := s.probeTarget(w, r)
	if !ok {
		return
	}
	var req struct {
		Name  string `json:"name"`
		Value Addr   `json:"value"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	if err := t.ProbeWriteRegister(r.Context(), actor(r), coreOf(r), req.Name, uint64(req.Value)); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
