package main

import (
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

func (s *Server) getMe(_ *core.RequestEvent, me *Caller) (any, error) {
	nights, err := loadNights(s.app.DB())
	if err != nil {
		return nil, err
	}
	var entered []struct {
		Night string `db:"night"`
		At    string `db:"at"`
	}
	if err := s.app.DB().Select("night", "at").From("admissions").Where(dbx.HashExp{"person": me.ID}).All(&entered); err != nil {
		return nil, err
	}
	at := map[string]string{}
	for _, x := range entered {
		at[x.Night] = x.At
	}
	list := []obj{}
	for i := range nights {
		n := nights[i].out()
		n["admitted_at"] = orNull(at[nights[i].Key])
		list = append(list, n)
	}
	return obj{
		"id": publicID(me.ID), "lane": orNull(me.Lane), "pass": me.Pass, "organiser": me.organiserOut(),
		"id_checked": me.IDChecked, "docs_required": me.DocsRequired,
		"entitlements": obj{"meals": me.Meals, "accommodation": me.Accommodation, "nights": me.Nights},
		"nights":       list, "server_time": stamp(s.now()),
	}, nil
}

// syncMe re-reads this person from the website, e.g. right after they uploaded an ID.
func (s *Server) syncMe(e *core.RequestEvent, me *Caller) (any, error) {
	in, err := body[struct {
		Token string `json:"website_access_token"`
	}](e)
	if err != nil {
		return nil, err
	}
	key := "sync:" + me.ID
	if s.limits.full(key, s.now(), 20, time.Minute) {
		return nil, fail(429, "RATE_LIMITED", "Too many tries. Wait a minute.")
	}
	s.limits.hit(key, s.now(), time.Minute)
	w, err := s.checkLogin(e.Request.Context(), in.Token)
	if err != nil {
		return nil, err
	}
	if cleanEmail(w.Email) != me.Email {
		return nil, fail(403, "WRONG_ACCOUNT", "That website login belongs to someone else.")
	}
	if _, err := s.savePerson(w); err != nil {
		return nil, err
	}
	return done, nil
}
