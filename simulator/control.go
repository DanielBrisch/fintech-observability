package main

import (
	_ "embed"
	"encoding/json"
	"net/http"
)

//go:embed page.html
var page []byte

func controlHandler(faults *injector) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(page)
	})
	mux.HandleFunc("GET /incidents", func(w http.ResponseWriter, _ *http.Request) {
		respond(w, http.StatusOK, faults.state())
	})
	mux.HandleFunc("POST /incidents/stop", func(w http.ResponseWriter, _ *http.Request) {
		faults.stop(wallClock())
		respond(w, http.StatusOK, faults.state())
	})
	mux.HandleFunc("POST /incidents/automatic", func(w http.ResponseWriter, _ *http.Request) {
		faults.toggleAutomatic()
		respond(w, http.StatusOK, faults.state())
	})
	mux.HandleFunc("POST /incidents/{name}", func(w http.ResponseWriter, r *http.Request) {
		chosen := findIncident(r.PathValue("name"))
		if chosen == nil {
			respond(w, http.StatusNotFound, object{"error": "unknown incident"})
			return
		}
		faults.trigger(chosen, wallClock())
		respond(w, http.StatusOK, faults.state())
	})
	return mux
}

func respond(w http.ResponseWriter, status int, body object) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(body)
}
