package api

import (
	"errors"
	"fmt"
	"mime"
	"net/http"
	"os"
	"path"
	"strconv"

	"github.com/lyx10101010/embedded-benchhub/internal/target"
	"github.com/lyx10101010/embedded-benchhub/internal/uploads"
)

// operatesAnyConsole reports whether a may operate at least one of t's
// consoles.
func operatesAnyConsole(t *target.Target, a target.Actor) bool {
	for _, c := range t.Consoles() {
		if t.Level(a, c.Name()) >= target.LevelOperate {
			return true
		}
	}
	return false
}

func (s *Server) transferRoutes(mux router) {
	mux.HandleFunc("POST /api/v1/targets/{target}/files", s.upload)
	mux.HandleFunc("GET /api/v1/targets/{target}/files/{id}", s.download)
	mux.HandleFunc("POST /api/v1/targets/{target}/consoles/{console}/send", s.sendFile)
	mux.HandleFunc("POST /api/v1/targets/{target}/consoles/{console}/flash", s.serialFlash)
	mux.HandleFunc("POST /api/v1/targets/{target}/consoles/{console}/put", s.putFile)
	mux.HandleFunc("POST /api/v1/targets/{target}/consoles/{console}/get", s.getFile)
}

// upload stores a file of any kind for a later transfer to the device.
func (s *Server) upload(w http.ResponseWriter, r *http.Request) {
	t, err := s.target(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	// A file is only good for sending to a console, so someone who may
	// only watch has no use for one.
	if !operatesAnyConsole(t, actor(r)) {
		writeErr(w, fmt.Errorf("%w: you may only watch this device", target.ErrForbidden))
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

// download serves a stored file, such as one an esptool run wrote on the
// board's console, to someone who may operate the board, as upload takes
// one only from them.
func (s *Server) download(w http.ResponseWriter, r *http.Request) {
	t, err := s.target(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if !operatesAnyConsole(t, actor(r)) {
		writeErr(w, fmt.Errorf("%w: you may only watch this device", target.ErrForbidden))
		return
	}
	if s.Uploads == nil {
		writeErr(w, errors.New("uploads are not available"))
		return
	}
	up, err := s.Uploads.Get(r.PathValue("id"))
	if err != nil {
		writeErr(w, notFound{err})
		return
	}
	f, err := os.Open(up.Path)
	if err != nil {
		writeErr(w, notFound{uploads.ErrNotFound})
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": up.Name}))
	http.ServeContent(w, r, up.Name, up.Uploaded, f)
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

// SerialFlashRequest is the body of the serial flash endpoint.
type SerialFlashRequest struct {
	// Files are uploaded files and the flash offsets they go to.
	Files []SerialFlashFile `json:"files"`
	// EraseAll erases the whole flash first; alone, it only erases.
	EraseAll bool `json:"erase_all,omitempty"`
}

// SerialFlashFile is one file of a serial flash.
type SerialFlashFile struct {
	FileID  string `json:"file_id"`
	Address Addr   `json:"address"`
}

// FlashParts looks up the uploaded files of a serial flash.
func FlashParts(store *uploads.Store, files []SerialFlashFile) ([]target.FlashPart, error) {
	if store == nil {
		return nil, errors.New("uploads are not available")
	}
	parts := make([]target.FlashPart, 0, len(files))
	for _, f := range files {
		up, err := store.Get(f.FileID)
		if err != nil {
			return nil, notFound{err}
		}
		parts = append(parts, target.FlashPart{File: up.Path, Name: up.Name, Address: uint64(f.Address)})
	}
	return parts, nil
}

func (s *Server) serialFlash(w http.ResponseWriter, r *http.Request) {
	t, err := s.target(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if !s.agentMayUse(w, r, groupSerialFlash) {
		return
	}
	var req SerialFlashRequest
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	parts, err := FlashParts(s.Uploads, req.Files)
	if err != nil {
		writeErr(w, err)
		return
	}
	res, err := t.SerialFlash(r.Context(), actor(r), r.PathValue("console"), parts, req.EraseAll)
	if err != nil {
		status, body := Classify(err)
		body.Partial = res.Log
		writeJSON(w, status, body)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// PutFileRequest is the body of the put endpoint: an uploaded file and
// where it goes on the board.
type PutFileRequest struct {
	FileID string `json:"file_id"`
	// Path is an absolute path on the board.
	Path string `json:"path"`
	// Mode is octal, like "755"; empty keeps the mode of the file it
	// replaces.
	Mode string `json:"mode,omitempty"`
}

// putFile writes an uploaded file on the board over an SSH console.
func (s *Server) putFile(w http.ResponseWriter, r *http.Request) {
	t, err := s.target(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var req PutFileRequest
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
	res, err := t.PutFile(r.Context(), actor(r), r.PathValue("console"), target.PutFileOptions{Path: req.Path, Data: data, Mode: req.Mode})
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// GetFileRequest is the body of the get endpoint.
type GetFileRequest struct {
	// Path is an absolute path on the board.
	Path string `json:"path"`
	// MaxBytes refuses a larger file; 0 means the most there is.
	MaxBytes int64 `json:"max_bytes,omitempty"`
}

// MD5Header carries the md5 of a file the get endpoint returns.
const MD5Header = "Benchhub-Md5"

// getFile answers with a file of the board, read over an SSH console. It
// is a POST: it runs a command on the board, under control of a console.
func (s *Server) getFile(w http.ResponseWriter, r *http.Request) {
	t, err := s.target(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var req GetFileRequest
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	data, res, err := t.GetFile(r.Context(), actor(r), r.PathValue("console"), req.Path, req.MaxBytes)
	if err != nil {
		writeErr(w, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Length", strconv.Itoa(len(data)))
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(res.Path)}))
	h.Set(MD5Header, res.MD5)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}
