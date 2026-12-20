package server

import (
	"net/http"
	"strings"

	"shelldeck/internal/config"
	"shelldeck/internal/shells"
)

func (s *Server) settingsRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/settings", func(w http.ResponseWriter, r *http.Request) {
		ok(w, s.Settings())
	})
	mux.HandleFunc("PUT /api/settings", func(w http.ResponseWriter, r *http.Request) {
		m := readJSON(r)
		defaults := config.Defaults()
		updates := map[string]string{}
		for key, raw := range m {
			if _, known := defaults[key]; !known {
				fail(w, "unknown_setting:"+key)
				return
			}
			value := strings.TrimSpace(toString(raw))
			if key == "default_shell" {
				valid := false
				for _, k := range shells.Kinds() {
					if k == value {
						valid = true
						break
					}
				}
				if !valid {
					fail(w, "invalid_shell")
					return
				}
			} else if v, good := config.Validate(key, value); good {
				value = v
			} else {
				fail(w, "invalid_"+key)
				return
			}
			updates[key] = value
		}
		for key, value := range updates {
			_ = s.Store.SetSetting(key, value)
		}
		ok(w, s.Settings())
	})
}

func toString(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}
