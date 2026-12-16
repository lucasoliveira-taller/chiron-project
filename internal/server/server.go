// Package server exposes the Copilot HTTP API.
package server

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"incidentcopilot/internal/core"
)

const maxBody = 1 << 20 // Alertmanager payloads are small; cap at 1 MiB.

// listLimit caps GET /api/incidents.
const listLimit = 200

// Register adds the core routes to mux:
//
//	POST /webhook/alertmanager   Alertmanager webhook v4
//	GET  /healthz
//	GET  /api/incidents          incidents, most recent first
//	GET  /api/incidents/{id}     one incident
func Register(mux *http.ServeMux, svc *core.Service, log *slog.Logger) {
	h := handlers{svc: svc, log: log}
	mux.HandleFunc("POST /webhook/alertmanager", h.webhook)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /api/incidents", h.list)
	mux.HandleFunc("GET /api/incidents/{id}", h.get)
}

type handlers struct {
	svc *core.Service
	log *slog.Logger
}

func (h handlers) webhook(w http.ResponseWriter, r *http.Request) {
	var msg core.AlertmanagerMessage
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&msg); err != nil {
		h.log.Warn("invalid webhook payload", "error", err)
		writeError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	if err := msg.Validate(); err != nil {
		h.log.Warn("invalid webhook payload", "error", err)
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	id, err := h.svc.Handle(r.Context(), msg)
	if err != nil {
		h.log.Error("handle webhook", "error", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"incidentId": id})
}

func (h handlers) list(w http.ResponseWriter, r *http.Request) {
	incs, err := h.svc.Store().List(r.Context(), listLimit)
	if err != nil {
		h.log.Error("list incidents", "error", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, incs)
}

func (h handlers) get(w http.ResponseWriter, r *http.Request) {
	inc, err := h.svc.Store().Get(r.Context(), r.PathValue("id"))
	if errors.Is(err, core.ErrNotFound) {
		writeError(w, http.StatusNotFound, "incident not found")
		return
	}
	if err != nil {
		h.log.Error("get incident", "error", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, inc)
}

func writeError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v) // the client went away; nothing left to do
}
