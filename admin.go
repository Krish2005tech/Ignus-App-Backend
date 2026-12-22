package main

import (
	"bytes"
	"crypto/subtle"
	"encoding/csv"
	"fmt"
	"slices"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/router"
)

func (s *Server) addAdminRoutes(g *router.RouterGroup[*core.RequestEvent]) {
	g.GET("/admin/dashboard", s.admin(s.dashboard))
	g.POST("/admin/nights/{id}/open", s.admin(s.openNight))
	g.POST("/admin/nights/{id}/close", s.admin(s.closeNight))
	g.PATCH("/admin/nights/{id}", s.admin(s.editNight))
	g.GET("/admin/nights/{id}/admissions", s.admin(s.nightAdmissions)).Bind(apis.Gzip())
	g.POST("/admin/nights/{id}/readmit", s.admin(s.readmit))
	g.GET("/admin/team", s.admin(s.team)).Bind(apis.Gzip())
	g.POST("/admin/team", s.admin(s.addMember))
	g.PATCH("/admin/team/{id}", s.admin(s.editMember))
	g.POST("/admin/team/import", s.admin(s.importTeam))
	g.GET("/admin/people", s.admin(s.people)).Bind(apis.Gzip())
	g.POST("/admin/people/{id}/id-check", s.admin(s.checkIDs))
	g.POST("/admin/people/{id}/block", s.admin(s.block))
	g.POST("/admin/guest-passes", s.admin(s.giveGuestPass))
	g.GET("/admin/audit", s.admin(s.auditLog)).Bind(apis.Gzip())
	g.POST("/admin/audit/export", s.admin(s.exportAudit))
}

// change runs an admin action and its audit line together: both are saved, or neither.
func (s *Server) change(me *Caller, do func(tx core.App) (action, target string, err error)) (any, error) {
	err := s.app.RunInTransaction(func(tx core.App) error {
		action, target, err := do(tx)
		if err != nil || action == "" {
			return err
		}
		return addAudit(tx, s.now(), me.Name, action, target)
	})
	if err != nil {
		return nil, err
	}
	return done, nil
}

// --- dashboard and nights ----------------------------------------------------------------

func (s *Server) dashboard(*core.RequestEvent, *Caller) (any, error) {
	db := s.app.DB()
	nights, err := loadNights(db)
	if err != nil {
		return nil, err
	}
	stats := []obj{}
	for _, n := range nights {
		var groups []struct {
			Lane   string `db:"lane"`
			LaneID string `db:"lane_id"`
			N      int    `db:"n"`
		}
		if err := db.Select("lane", "lane_id", "COUNT(*) AS n").From("admissions").Where(dbx.HashExp{"night": n.Key}).GroupBy("lane", "lane_id").All(&groups); err != nil {
			return nil, err
		}
		total, byLane, byLaneID, refused := 0, map[string]int{}, map[string]int{}, 0
		for _, g := range groups {
			total += g.N
			byLaneID[g.LaneID] += g.N
			if g.Lane != "" {
				byLane[g.Lane] += g.N
			}
		}
		if err := db.Select("COUNT(*)").From("scans").Where(dbx.And(dbx.HashExp{"night": n.Key}, dbx.NotIn("result", "ADMITTED", "VIP_ADMITTED"))).Row(&refused); err != nil {
			return nil, err
		}
		stats = append(stats, obj{"id": n.Key, "admitted": total, "by_lane": byLane, "by_lane_id": byLaneID, "refused": refused})
	}

	everyone, err := loadEveryone(db)
	if err != nil {
		return nil, err
	}
	counts := countFilters(everyone)
	latest, err := scanList(db.Select("details").From("scans").OrderBy("at DESC", "rowid DESC").Limit(8))
	if err != nil {
		return nil, err
	}
	type readmitRow struct {
		Name   string `db:"name" json:"name"`
		Night  string `db:"night" json:"night_id"`
		Reason string `db:"reason" json:"reason"`
		At     string `db:"at" json:"at"`
		By     string `db:"by" json:"by"`
	}
	readmits := []readmitRow{}
	if err := db.Select("p.name", "r.night", "r.reason", "r.at", "r.by").From("readmits r").InnerJoin("people p", dbx.NewExp("p.id = r.person")).OrderBy("r.at DESC").Limit(20).All(&readmits); err != nil {
		return nil, err
	}
	doubles, err := doubleEntries(db)
	if err != nil {
		return nil, err
	}
	return obj{"nights": stats, "ids_to_check": counts["ids_to_check"], "pending_passes": counts["pass_pending"], "latest_scans": latest, "readmits": readmits, "double_entries": doubles}, nil
}

type entryPoint struct {
	LaneID string `json:"lane_id"`
	At     string `json:"at"`
}

type doubleEntry struct {
	Person  string       `json:"person_id"`
	Name    string       `json:"name"`
	Night   string       `json:"night_id"`
	Entries []entryPoint `json:"entries"`
}

func doubleEntries(db dbx.Builder) ([]*doubleEntry, error) {
	var rows []struct {
		Person      string `db:"person"`
		Name        string `db:"name"`
		Night       string `db:"night"`
		LaneID      string `db:"lane_id"`
		At          string `db:"at"`
		FirstLaneID string `db:"first_lane_id"`
		FirstAt     string `db:"first_at"`
	}
	if err := db.Select("s.person", "p.name", "s.night", "s.lane_id", "s.at", "s.first_lane_id", "s.first_at").From("scans s").InnerJoin("people p", dbx.NewExp("p.id = s.person")).
		Where(dbx.HashExp{"s.sync_status": duplicate}).OrderBy("s.at").All(&rows); err != nil {
		return nil, err
	}
	out, found := []*doubleEntry{}, map[string]*doubleEntry{}
	for _, r := range rows {
		k := r.Person + "|" + r.Night
		d := found[k]
		if d == nil {
			d = &doubleEntry{Person: publicID(r.Person), Name: r.Name, Night: r.Night, Entries: []entryPoint{{r.FirstLaneID, r.FirstAt}}}
			found[k] = d
			out = append(out, d)
		}
		d.Entries = append(d.Entries, entryPoint{r.LaneID, r.At})
	}
	slices.Reverse(out) // newest first
	return out, nil
}

func findNight(db dbx.Builder, key string) (*Night, error) {
	n, err := one[Night](db.Select("*").From("nights").Where(dbx.HashExp{"key": key}))
	if err == nil && n == nil {
		err = fail(404, "NOT_FOUND", "There is no such night.")
	}
	return n, err
}

func (s *Server) openNight(e *core.RequestEvent, me *Caller) (any, error) {
	return s.change(me, func(tx core.App) (string, string, error) {
		n, err := findNight(tx.DB(), e.Request.PathValue("id"))
		if err != nil {
			return "", "", err
		}
		_, err = tx.DB().NewQuery("UPDATE nights SET is_open = (key = {:key})").Bind(dbx.Params{"key": n.Key}).Execute() // closes the other one
		return "Opened scanning", n.Name, err
	})
}

func (s *Server) closeNight(e *core.RequestEvent, me *Caller) (any, error) {
	return s.change(me, func(tx core.App) (string, string, error) {
		n, err := findNight(tx.DB(), e.Request.PathValue("id"))
		if err != nil {
			return "", "", err
		}
		_, err = tx.DB().Update("nights", dbx.Params{"is_open": false}, dbx.HashExp{"key": n.Key}).Execute()
		return "Closed scanning", n.Name, err
	})
}

func (s *Server) editNight(e *core.RequestEvent, me *Caller) (any, error) {
	in, err := body[struct {
		VIPOnce *bool `json:"vip_single_entry"`
	}](e)
	if err != nil {
		return nil, err
	}
	if in.VIPOnce == nil {
		return nil, fail(400, "VALIDATION_ERROR", "Nothing to change.")
	}
	return s.change(me, func(tx core.App) (string, string, error) {
		n, err := findNight(tx.DB(), e.Request.PathValue("id"))
		if err != nil {
			return "", "", err
		}
		_, err = tx.DB().Update("nights", dbx.Params{"vip_single_entry": *in.VIPOnce}, dbx.HashExp{"key": n.Key}).Execute()
		if *in.VIPOnce {
			return "VIP re-entry turned off", n.Name, err
		}
		return "VIP re-entry turned on", n.Name, err
	})
}

func (s *Server) nightAdmissions(e *core.RequestEvent, _ *Caller) (any, error) {
	night := e.Request.PathValue("id")
	var rows []struct {
		Admission
		Name   string `db:"name"`
		Nights string `db:"nights"`
	}
	where := []dbx.Expression{dbx.HashExp{"a.night": night}}
	if q := strings.TrimSpace(e.Request.URL.Query().Get("q")); q != "" {
		where = append(where, dbx.Or(contains("p.name", q), contains("p.ignus_id", q)))
	}
	err := s.app.DB().Select("a.person", "a.night", "a.lane", "a.lane_id", "a.at", "p.name",
		"(SELECT GROUP_CONCAT(b.night) FROM admissions b WHERE b.person = a.person) AS nights").
		From("admissions a").InnerJoin("people p", dbx.NewExp("p.id = a.person")).Where(dbx.And(where...)).OrderBy("a.at DESC").Limit(200).All(&rows)
	if err != nil {
		return nil, err
	}
	out := []obj{}
	for _, r := range rows {
		out = append(out, obj{"person_id": publicID(r.Person), "name": r.Name, "night_id": r.Night, "lane": orNull(r.Lane), "lane_id": r.LaneID, "at": r.At, "admitted_nights": splitList(r.Nights)})
	}
	return obj{"admissions": out}, nil
}

func (s *Server) readmit(e *core.RequestEvent, me *Caller) (any, error) {
	in, err := body[struct {
		PersonID string `json:"person_id"`
		Reason   string `json:"reason"`
	}](e)
	if err != nil {
		return nil, err
	}
	person, reason := databaseID(in.PersonID), short(in.Reason)
	if reason == "" {
		return nil, fail(400, "VALIDATION_ERROR", "Write a reason.")
	}
	return s.change(me, func(tx core.App) (string, string, error) {
		n, err := findNight(tx.DB(), e.Request.PathValue("id"))
		if err != nil {
			return "", "", err
		}
		a, err := admissionOf(tx.DB(), person, n.Key)
		if err != nil {
			return "", "", err
		}
		p, err := findPerson(tx.DB(), person)
		if err != nil {
			return "", "", err
		}
		if a == nil {
			return "", "", fail(404, "NOT_ADMITTED", "They have not entered this night.")
		}
		now := stamp(s.now())
		if _, err := tx.DB().Delete("admissions", dbx.HashExp{"person": person, "night": n.Key}).Execute(); err != nil {
			return "", "", err
		}
		if err := addChange(tx, "out", person, n.Key, a.LaneID, now); err != nil {
			return "", "", err
		}
		_, err = tx.DB().Insert("readmits", dbx.Params{"id": core.GenerateDefaultRandomId(), "person": person, "night": n.Key, "reason": reason, "by": me.Name, "at": now}).Execute()
		return fmt.Sprintf("Re-admit, %s (%s)", n.Name, reason), p.Name, err
	})
}

// short cleans text typed by an admin.
func short(s string) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) > 200 {
		r = r[:200]
	}
	return string(r)
}

// --- team -----------------------------------------------------------------------------------

func (s *Server) team(*core.RequestEvent, *Caller) (any, error) {
	type member struct {
		Organiser
		HasAccount bool `db:"has_account" json:"has_account"`
	}
	list := []member{}
	err := s.app.DB().Select("o.*", "EXISTS (SELECT 1 FROM people p WHERE p.email = o.email AND p.in_website = 1) AS has_account").From("organisers o").OrderBy("o.active DESC", "o.name").All(&list)
	return obj{"members": list}, err
}

type memberInput struct {
	Name    *string `json:"name"`
	RollNo  *string `json:"roll_no"`
	Phone   *string `json:"phone"`
	Team    *string `json:"team"`
	VIPLane *bool   `json:"vip_lane"`
	CanScan *bool   `json:"can_scan"`
	IsAdmin *bool   `json:"is_admin"`
	Active  *bool   `json:"active"`
}

// onto copies the given fields to a member. The email always follows from the roll number.
func (in *memberInput) onto(o *Organiser) error {
	for _, f := range []struct{ from, to *string }{{in.Name, &o.Name}, {in.RollNo, &o.RollNo}, {in.Phone, &o.Phone}, {in.Team, &o.Team}} {
		if f.from != nil {
			*f.to = short(*f.from)
		}
	}
	for _, f := range []struct{ from, to *bool }{{in.VIPLane, &o.VIPLane}, {in.CanScan, &o.CanScan}, {in.IsAdmin, &o.IsAdmin}, {in.Active, &o.Active}} {
		if f.from != nil {
			*f.to = *f.from
		}
	}
	o.RollNo = strings.ToUpper(strings.ReplaceAll(o.RollNo, " ", ""))
	o.Email = strings.ToLower(o.RollNo) + instiDomain
	if o.Name == "" {
		return fail(400, "VALIDATION_ERROR", "Every member needs a name.")
	}
	if !rollPattern.MatchString(o.RollNo) {
		return fail(400, "VALIDATION_ERROR", "The roll number of "+o.Name+" looks wrong.")
	}
	return nil
}

func saveMember(tx core.App, o *Organiser, isNew bool) error {
	row := dbx.Params{"name": o.Name, "roll_no": o.RollNo, "email": o.Email, "phone": o.Phone, "team": o.Team, "vip_lane": o.VIPLane, "can_scan": o.CanScan, "is_admin": o.IsAdmin, "active": o.Active}
	if !isNew {
		_, err := tx.DB().Update("organisers", row, dbx.HashExp{"id": o.ID}).Execute()
		return err
	}
	row["id"], row["source"], row["added_at"] = core.GenerateDefaultRandomId(), o.Source, o.AddedAt
	_, err := tx.DB().Insert("organisers", row).Execute()
	return err
}

func memberByRoll(db dbx.Builder, roll string) (*Organiser, error) {
	return one[Organiser](db.Select("*").From("organisers").Where(dbx.HashExp{"roll_no": roll}))
}

func (s *Server) addMember(e *core.RequestEvent, me *Caller) (any, error) {
	in, err := body[memberInput](e)
	if err != nil {
		return nil, err
	}
	in.Active = nil
	return s.change(me, func(tx core.App) (string, string, error) {
		o := &Organiser{Active: true, Source: "MANUAL", AddedAt: stamp(s.now())}
		if err := in.onto(o); err != nil {
			return "", "", err
		}
		old, err := memberByRoll(tx.DB(), o.RollNo)
		if err != nil {
			return "", "", err
		}
		if old != nil {
			return "", "", fail(409, "ALREADY_ON_TEAM", old.Name+" is already in the team list. Edit them instead.")
		}
		return "Added team member" + rights(o), o.Name, saveMember(tx, o, true)
	})
}

// rights lists what someone may do, for the audit log.
func rights(o *Organiser) string {
	var r []string
	for _, x := range []struct {
		on   bool
		name string
	}{{o.VIPLane, "VIP lane"}, {o.CanScan, "can scan"}, {o.IsAdmin, "admin"}, {!o.Active, "turned off"}} {
		if x.on {
			r = append(r, x.name)
		}
	}
	if len(r) == 0 {
		return ""
	}
	return " (" + strings.Join(r, ", ") + ")"
}

func (s *Server) editMember(e *core.RequestEvent, me *Caller) (any, error) {
	in, err := body[memberInput](e)
	if err != nil {
		return nil, err
	}
	return s.change(me, func(tx core.App) (string, string, error) {
		o, err := one[Organiser](tx.DB().Select("*").From("organisers").Where(dbx.HashExp{"id": e.Request.PathValue("id")}))
		if err != nil {
			return "", "", err
		}
		if o == nil {
			return "", "", fail(404, "NOT_FOUND", "They are not in the team list.")
		}
		email := o.Email
		if err := in.onto(o); err != nil {
			return "", "", err
		}
		if o.ID == me.Org.ID && (!o.IsAdmin || !o.Active || o.Email != email) {
			return "", "", fail(409, "OWN_ACCESS", "You can’t remove your own admin access. Ask another admin.")
		}
		other, err := memberByRoll(tx.DB(), o.RollNo)
		if err != nil {
			return "", "", err
		}
		if other != nil && other.ID != o.ID {
			return "", "", fail(409, "ALREADY_ON_TEAM", "That roll number belongs to "+other.Name+".")
		}
		return "Edited team member" + rights(o), o.Name, saveMember(tx, o, false)
	})
}

func (s *Server) importTeam(e *core.RequestEvent, me *Caller) (any, error) {
	in, err := body[struct {
		Members  []memberInput `json:"members"`
		FileName string        `json:"file_name"`
	}](e)
	if err != nil {
		return nil, err
	}
	if len(in.Members) == 0 || len(in.Members) > 2000 {
		return nil, fail(400, "VALIDATION_ERROR", "Import between 1 and 2000 members at a time.")
	}
	file := short(in.FileName)
	return s.change(me, func(tx core.App) (string, string, error) {
		for i := range in.Members {
			m := &in.Members[i]
			m.Active = nil
			o := &Organiser{Source: "CSV:" + file, AddedAt: stamp(s.now())}
			if err := m.onto(o); err != nil {
				return "", "", err
			}
			old, err := memberByRoll(tx.DB(), o.RollNo)
			if err != nil {
				return "", "", err
			}
			if old != nil {
				if err := m.onto(old); err != nil {
					return "", "", err
				}
				if o = old; o.ID == me.Org.ID {
					o.IsAdmin = true // a file must not lock you out
				}
			}
			o.Active = true
			if err := saveMember(tx, o, old == nil); err != nil {
				return "", "", err
			}
		}
		return fmt.Sprintf("Imported %d team members", len(in.Members)), file, nil
	})
}

// --- people ------------------------------------------------------------------------------------

var peopleFilters = map[string]func(a *Access) bool{
	"ids_to_check": func(a *Access) bool { return a.DocsRequired && a.HasGovtID && a.HasCollegeID && !a.IDChecked },
	"ids_checked":  func(a *Access) bool { return a.DocsRequired && a.IDChecked },
	"pass_active":  func(a *Access) bool { return a.Pass != nil && a.Pass.Status == "ACTIVE" },
	"pass_pending": func(a *Access) bool { return a.Pass == nil || a.Pass.Status == "PENDING" },
	"guests":       func(a *Access) bool { return a.Pass != nil && a.Pass.Tier == "GUEST" },
	"blocked":      func(a *Access) bool { return a.Blocked },
}

func countFilters(all []*Access) map[string]int {
	out := map[string]int{}
	for name, f := range peopleFilters {
		out[name] = 0
		for _, a := range all {
			if f(a) {
				out[name]++
			}
		}
	}
	return out
}

func (s *Server) people(e *core.RequestEvent, _ *Caller) (any, error) {
	filter := peopleFilters[e.Request.URL.Query().Get("filter")]
	if filter == nil {
		return nil, fail(400, "BAD_FILTER", "Unknown filter.")
	}
	q := strings.ToLower(strings.TrimSpace(e.Request.URL.Query().Get("q")))
	db := s.app.DB()
	all, err := loadEveryone(db)
	if err != nil {
		return nil, err
	}
	entered := map[string]string{}
	var rows []Admission
	if err := db.Select("a.person", "a.at").From("admissions a").InnerJoin("nights n", dbx.NewExp("n.key = a.night AND n.is_open = 1")).All(&rows); err != nil {
		return nil, err
	}
	for _, r := range rows {
		entered[r.Person] = r.At
	}
	list := []obj{}
	for _, a := range all {
		if len(list) == 200 {
			break // enough for a phone screen: search to narrow it down
		}
		if filter(a) && strings.Contains(strings.ToLower(a.Name+" "+a.IgnusID+" "+a.Email+" "+a.Phone), q) {
			list = append(list, a.personOut(entered[a.ID]))
		}
	}
	return obj{"people": list, "counts": countFilters(all)}, nil
}

func findPerson(db dbx.Builder, id string) (*Person, error) {
	p, err := one[Person](db.Select("*").From("people").Where(dbx.HashExp{"id": databaseID(id)}))
	if err == nil && p == nil {
		err = fail(404, "NOT_FOUND", "There is no such person.")
	}
	return p, err
}

func (s *Server) checkIDs(e *core.RequestEvent, me *Caller) (any, error) {
	in, err := body[struct {
		Checked bool `json:"checked"`
	}](e)
	if err != nil {
		return nil, err
	}
	return s.change(me, func(tx core.App) (string, string, error) {
		p, err := findPerson(tx.DB(), e.Request.PathValue("id"))
		if err != nil {
			return "", "", err
		}
		action := "Marked IDs as checked"
		if !in.Checked {
			action = "Removed ID check"
		} else if !p.HasGovtID || !p.HasCollegeID {
			return "", "", fail(409, "DOCS_MISSING", "They have not uploaded both IDs yet.")
		}
		_, err = tx.DB().Update("people", dbx.Params{"id_checked": in.Checked}, dbx.HashExp{"id": p.ID}).Execute()
		return action, p.Name, err
	})
}

func (s *Server) block(e *core.RequestEvent, me *Caller) (any, error) {
	in, err := body[struct {
		Blocked bool   `json:"blocked"`
		Reason  string `json:"reason"`
	}](e)
	if err != nil {
		return nil, err
	}
	reason := short(in.Reason)
	if in.Blocked && reason == "" {
		return nil, fail(400, "VALIDATION_ERROR", "Write a reason.")
	}
	return s.change(me, func(tx core.App) (string, string, error) {
		p, err := findPerson(tx.DB(), e.Request.PathValue("id"))
		if err != nil {
			return "", "", err
		}
		action := "Blocked pass (" + reason + ")"
		if !in.Blocked {
			action, reason = "Unblocked pass", ""
		}
		_, err = tx.DB().Update("people", dbx.Params{"blocked": in.Blocked, "blocked_reason": reason}, dbx.HashExp{"id": p.ID}).Execute()
		return action, p.Name, err
	})
}

func (s *Server) giveGuestPass(e *core.RequestEvent, me *Caller) (any, error) {
	in, err := body[struct {
		RequestID string   `json:"request_id"`
		Name      string   `json:"name"`
		Email     string   `json:"email"`
		Phone     string   `json:"phone"`
		Lane      string   `json:"lane"`
		Nights    []string `json:"nights"`
		Reason    string   `json:"reason"`
	}](e)
	if err != nil {
		return nil, err
	}
	name, email, reason := short(in.Name), cleanEmail(in.Email), short(in.Reason)
	if name == "" || reason == "" || !slices.Contains([]string{"GOLD", "SILVER", "VIP"}, in.Lane) || len(in.Nights) == 0 || !validScanID(in.RequestID) {
		return nil, fail(400, "VALIDATION_ERROR", "Name, lane, night and reason are needed.")
	}
	if email != "" && (!strings.Contains(email, "@") || strings.ContainsAny(email, " ,;")) {
		return nil, fail(400, "VALIDATION_ERROR", "That email looks wrong.")
	}
	var id string
	_, err = s.change(me, func(tx core.App) (string, string, error) {
		db := tx.DB()
		// The same request again, because the first reply got lost.
		same, err := one[Guest](db.Select("person", "lane", "nights").From("guest_passes").Where(dbx.HashExp{"request_id": in.RequestID}))
		if err != nil {
			return "", "", err
		}
		if same != nil {
			id = same.Person
			return "", "", nil
		}
		nights, err := loadNights(db)
		if err != nil {
			return "", "", err
		}
		keys, names := []string{}, []string{}
		for _, n := range nights {
			if slices.Contains(in.Nights, n.Key) {
				keys, names = append(keys, n.Key), append(names, n.Name)
			}
		}
		if len(keys) == 0 {
			return "", "", fail(400, "VALIDATION_ERROR", "Pick at least one night.")
		}

		var p *Person
		if email != "" {
			if strings.HasSuffix(email, instiDomain) {
				return "", "", fail(409, "ALREADY_HAS_PASS", "IIT Jodhpur students already have a pass. For VIP entry, add them to the team.")
			}
			if p, err = one[Person](db.Select("*").From("people").Where(dbx.HashExp{"email": email})); err != nil {
				return "", "", err
			}
		}
		if p != nil {
			a, err := accessOf(db, p, nights)
			if err != nil {
				return "", "", err
			}
			if p.Blocked {
				return "", "", fail(409, "BLOCKED", p.Name+" is blocked. Unblock them first.")
			}
			if a.Pass != nil && a.Pass.Status != "PENDING" {
				return "", "", fail(409, "ALREADY_HAS_PASS", p.Name+" already has a pass.")
			}
			id = p.ID
		} else {
			var given int
			if err := db.Select("COUNT(*)").From("guest_passes").Row(&given); err != nil {
				return "", "", err
			}
			id = core.GenerateDefaultRandomId()
			// in_website stays off until the website confirms this email.
			row := newPersonRow(&Person{ID: id, Name: name, Email: email, Phone: short(in.Phone), College: "Guest", IgnusID: fmt.Sprintf("GUEST-%04d", given+1), SyncedAt: stamp(s.now())})
			if _, err := db.Insert("people", row).Execute(); err != nil {
				return "", "", err
			}
		}
		_, err = db.Insert("guest_passes", dbx.Params{"id": core.GenerateDefaultRandomId(), "person": id, "request_id": in.RequestID, "lane": in.Lane, "nights": strings.Join(keys, ","), "reason": reason, "given_by": me.Name, "given_at": stamp(s.now())}).Execute()
		return fmt.Sprintf("Gave guest pass: %s lane, %s (%s)", in.Lane, strings.Join(names, ", "), reason), name, err
	})
	if err != nil {
		return nil, err
	}
	return obj{"id": publicID(id)}, nil
}

// --- audit log ------------------------------------------------------------------------------------

type auditRow struct {
	At     string `db:"at" json:"at"`
	Actor  string `db:"actor" json:"actor"`
	Action string `db:"action" json:"action"`
	Target string `db:"target" json:"target"`
}

func (s *Server) auditLog(*core.RequestEvent, *Caller) (any, error) {
	rows := []auditRow{}
	err := s.app.DB().Select("at", "actor", "action", "target").From("audit").OrderBy("at DESC", "rowid DESC").Limit(500).All(&rows)
	return obj{"entries": rows}, err
}

// csvText is sent as text instead of JSON.
type csvText string

const (
	exportTries = 5
	exportWait  = 15 * time.Minute
)

func (s *Server) exportAudit(e *core.RequestEvent, me *Caller) (any, error) {
	in, err := body[struct {
		Password string `json:"password"`
	}](e)
	if err != nil {
		return nil, err
	}
	key := "export:" + me.ID
	if s.limits.full(key, s.now(), exportTries, exportWait) {
		return nil, fail(429, "RATE_LIMITED", "Too many wrong tries. Wait 15 minutes.")
	}
	if subtle.ConstantTimeCompare([]byte(in.Password), []byte(s.cfg.ExportPassword)) != 1 {
		s.limits.hit(key, s.now(), exportWait)
		return nil, fail(403, "WRONG_PASSWORD", "Wrong export password.")
	}
	var rows []auditRow
	if err := s.app.DB().Select("at", "actor", "action", "target").From("audit").OrderBy("at DESC", "rowid DESC").All(&rows); err != nil {
		return nil, err
	}
	var out bytes.Buffer
	w := csv.NewWriter(&out)
	w.Write([]string{"time (India)", "admin", "action", "target"})
	for _, r := range rows {
		at := r.At
		if t, err := time.Parse(time.RFC3339, r.At); err == nil {
			at = t.In(ist).Format("2006-01-02 15:04:05")
		}
		w.Write([]string{at, safeCell(r.Actor), safeCell(r.Action), safeCell(r.Target)})
	}
	w.Flush()
	if _, err := s.change(me, func(core.App) (string, string, error) {
		return "Exported audit log", fmt.Sprintf("%d entries", len(rows)), nil
	}); err != nil {
		return nil, err
	}
	return csvText(out.String()), nil
}
