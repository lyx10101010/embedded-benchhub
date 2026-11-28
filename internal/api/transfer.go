package api

import (
	"errors"
	"net/http"
	"os"

	"github.com/lyx10101010/embedded-benchhub/internal/target"
	"github.com/lyx10101010/embedded-benchhub/internal/uploads"
)

func (s *Server) transferRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/targets/{target}/files", s.upload)
	mux.HandleFunc("POST /api/v1/targets/{target}/consoles/{console}/send", s.sendFile)
}

// upload stores a file of any kind for a later transfer to the device.
func (s *Server) upload(w http.ResponseWriter, r *http.Request) {
	if _, err := s.target(r); err != nil {
		writeErr(w, err)
		return
	}
	if actor(r).Role == target.RoleViewer {
		writeErr(w, target.ErrReadOnly)
		return
	}
	if s.Uploads == nil {
		writeErr(w, errors.New("uploads are not available"))
		return
	}
	name := r.URL.Query().Get("name")
	if name == "" {
		writeErr(w, errors.New("give the file name as ?name=uImage.bin"))
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, uploads.MaxSize+1)
	f, err := s.Uploads.SaveAny(name, r.Body)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, f)
}

// SendFileRequest is the body of the send endpoint.
type SendFileRequest struct {
	// Protocol is kermit or ymodem.
	Protocol string `json:"protocol"`
	FileID   string `json:"file_id"`
	// Command is typed before the transfer, for example "loadb".
	Command string `json:"command,omitempty"`
}

func (s *Server) sendFile(w http.ResponseWriter, r *http.Request) {
	t, err := s.target(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var req SendFileRequest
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
	data, err := os.ReadFile(f.Path)
	if err != nil {
		writeErr(w, notFound{uploads.ErrNotFound})
		return
	}
	res, err := t.SendFile(r.Context(), actor(r), r.PathValue("console"), target.SendFileOptions{
		Protocol: req.Protocol, Name: f.Name, Data: data, Command: req.Command,
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}
