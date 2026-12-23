package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// Everything here is edited in the PocketBase dashboard and is the same for everyone.

func rowsOf(app core.App, table, order string) ([]*core.Record, error) {
	return app.FindRecordsByFilter(table, "", order, 0, 0)
}

func buildContent(app core.App) (obj, error) {
	out := obj{}
	for _, t := range []struct {
		name, table, order string
		row                func(r *core.Record) any
	}{
		{"meals", "meals", "position,starts_at", func(r *core.Record) any {
			return obj{"id": r.GetString("key"), "label": r.GetString("label"), "starts_at": istToISO(r.GetString("starts_at")), "ends_at": istToISO(r.GetString("ends_at")), "venue": r.GetString("venue")}
		}},
		{"events", "events", "starts_at,position", func(r *core.Record) any {
			return obj{"id": r.GetString("key"), "title": r.GetString("title"), "category": r.GetString("category"), "starts_at": orNull(istToISO(r.GetString("starts_at"))), "ends_at": orNull(istToISO(r.GetString("ends_at"))), "venue": r.GetString("venue"), "team_size": r.GetString("team_size"), "description": r.GetString("description")}
		}},
		{"extra_events", "extra_events", "starts_at,position", func(r *core.Record) any {
			return obj{"id": r.Id, "title": r.GetString("title"), "category": r.GetString("category"), "starts_at": istToISO(r.GetString("starts_at")), "ends_at": istToISO(r.GetString("ends_at")), "venue": r.GetString("venue"), "description": r.GetString("description")}
		}},
		{"event_notices", "event_notices", "event_id", func(r *core.Record) any {
			return obj{"event_id": r.GetString("event_id"), "status": r.GetString("status"), "note": r.GetString("note"), "venue": r.GetString("venue"), "starts_at": orNull(istToISO(r.GetString("starts_at"))), "ends_at": orNull(istToISO(r.GetString("ends_at")))}
		}},
		{"contacts", "contacts", "position,name", func(r *core.Record) any {
			return obj{"name": r.GetString("name"), "role": r.GetString("role"), "phone": r.GetString("phone")}
		}},
		{"gate_timings", "gate_timings", "position,gate", func(r *core.Record) any {
			return obj{"gate": r.GetString("gate"), "timing": r.GetString("timing")}
		}},
		{"rules", "rules", "position,id", func(r *core.Record) any { return r.GetString("rule") }},
		{"faqs", "faqs", "position,id", func(r *core.Record) any {
			return obj{"category": r.GetString("category"), "question": r.GetString("question"), "answer": r.GetString("answer")}
		}},
	} {
		records, err := rowsOf(app, t.table, t.order)
		if err != nil {
			return nil, err
		}
		list := []any{}
		for _, r := range records {
			list = append(list, t.row(r))
		}
		out[t.name] = list
	}

	settings, err := rowsOf(app, "settings", "id")
	if err != nil {
		return nil, err
	}
	guide, links, minimum := []string{}, obj{"website": "", "maps": "", "rulebook": ""}, ""
	if len(settings) > 0 {
		r := settings[0]
		links = obj{"website": r.GetString("website_url"), "maps": r.GetString("maps_url"), "rulebook": r.GetString("rulebook_url")}
		minimum = r.GetString("min_app_version")
		for _, line := range strings.Split(r.GetString("wifi_guide"), "\n") {
			if line = strings.TrimSpace(line); line != "" {
				guide = append(guide, line)
			}
		}
	}
	out["links"], out["min_app_version"], out["wifi_guide"] = links, orNull(minimum), guide

	// The version comes from the content itself, so no edit can be missed.
	data, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	out["version"] = hex.EncodeToString(sum[:8])
	return out, nil
}

func (s *Server) getContent(e *core.RequestEvent, _ *Caller) (any, error) {
	c, err := buildContent(s.app)
	if err != nil {
		return nil, err
	}
	if e.Request.URL.Query().Get("since") == c["version"] {
		return obj{"unchanged": true, "version": c["version"]}, nil
	}
	return c, nil
}
