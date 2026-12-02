package httpapi

import (
	"fmt"
	"net/http"
	"strconv"

	"gemrelay/internal/logging"
)

func handleAdminLogs(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	switch r.Method {
	case http.MethodDelete:
		logging.Clear()
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	case http.MethodGet:
		query := r.URL.Query()
		filter := logging.Filter{Source: query.Get("source"), Level: query.Get("level"), Query: query.Get("q")}
		if tail, err := strconv.Atoi(query.Get("tail")); err == nil {
			filter.Tail = tail
		}
		if sinceID, err := strconv.ParseInt(query.Get("since_id"), 10, 64); err == nil {
			filter.SinceID = sinceID
		}
		entries := logging.Recent(filter)
		if query.Get("format") == "text" {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			for _, entry := range entries {
				fmt.Fprintln(w, entry.Raw)
			}
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"total": len(entries), "items": entries})
	default:
		w.Header().Set("Allow", "GET, DELETE")
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}
