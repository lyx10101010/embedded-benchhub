package api

import (
	"net/http"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

func (s *Server) powerRoutes(mux *http.ServeMux) {
	p := "/api/v1/targets/{target}/power"
	mux.HandleFunc("GET "+p, s.powerStatus)
	mux.HandleFunc("POST "+p+"/on", func(w http.ResponseWriter, r *http.Request) { s.powerSet(w, r, true) })
	mux.HandleFunc("POST "+p+"/off", func(w http.ResponseWriter, r *http.Request) { s.powerSet(w, r, false) })
	mux.HandleFunc("POST "+p+"/cycle", s.powerCycle)
}

func (s *Server) powerDone(w http.ResponseWriter, t *target.Target, err error) {
	if err == nil {
		var st target.PowerStatus
		if st, err = t.PowerStatus(); err == nil {
			writeJSON(w, http.StatusOK, st)
			return
		}
	}
	writeErr(w, err)
}

func (s *Server) powerStatus(w http.ResponseWriter, r *http.Request) {
	t, err := s.target(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	s.powerDone(w, t, t.MayRead(actor(r), ""))
}

func (s *Server) powerSet(w http.ResponseWriter, r *http.Request, on bool) {
	t, err := s.target(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	s.powerDone(w, t, t.PowerSet(r.Context(), actor(r), on))
}

func (s *Server) powerCycle(w http.ResponseWriter, r *http.Request) {
	t, err := s.target(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var req struct {
		// OffMS is how long the power stays off; 0 uses the device's
		// setting.
		OffMS int `json:"off_ms"`
	}
	if r.ContentLength != 0 {
		if err := decode(r, &req); err != nil {
			writeErr(w, err)
			return
		}
	}
	s.powerDone(w, t, t.PowerCycle(r.Context(), actor(r), time.Duration(req.OffMS)*time.Millisecond))
}
