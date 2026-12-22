package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/router"
)

// lane_id → which lane it serves. The Help Desk takes everyone.
var laneIDs = map[string]string{"L-GOLD": "GOLD", "L-SILVER": "SILVER", "L-VIP": "VIP", "L-HELP": "ANY"}

// Scan is one answer to a scanner, exactly as the app receives it.
type Scan struct {
	ID          string  `json:"id"`
	Result      string  `json:"result"`
	Message     string  `json:"message"`
	At          string  `json:"at"`
	Lane        *string `json:"lane"`
	LaneID      string  `json:"lane_id"`
	Night       *string `json:"night_id"`
	Via         string  `json:"via"`
	ScannedBy   string  `json:"scanned_by"`
	FirstAt     string  `json:"first_at,omitempty"`
	FirstLaneID string  `json:"first_lane_id,omitempty"`
	Offline     bool    `json:"offline"`
	Person      *gate   `json:"person,omitempty"`
}

// gate is what the person at the gate sees.
type gate struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	IgnusID      string `json:"ignus_id"`
	College      string `json:"college"`
	Team         any    `json:"team"`
	Pass         *Pass  `json:"pass"`
	IDChecked    bool   `json:"id_checked"`
	DocsRequired bool   `json:"docs_required"`
}

func (a *Access) gate() gate {
	return gate{publicID(a.ID), a.Name, a.IgnusID, a.College, a.team(), a.Pass, a.IDChecked, a.DocsRequired}
}

func ptr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

type Admission struct {
	Person string `db:"person"`
	Night  string `db:"night"`
	Lane   string `db:"lane"`
	LaneID string `db:"lane_id"`
	At     string `db:"at"`
}

type savedScan struct {
	ID         string `db:"id"`
	Person     string `db:"person"`
	Night      string `db:"night"`
	Result     string `db:"result"`
	ScannedBy  string `db:"scanned_by"`
	SyncStatus string `db:"sync_status"`
	Input      string `db:"input"`
	Details    string `db:"details"`
}

func (s *Server) addScanRoutes(g *router.RouterGroup[*core.RequestEvent]) {
	g.GET("/me/qr-secret", s.loggedIn(s.qrSecret))
	g.GET("/scan/state", s.scanner(s.scanState))
	g.POST("/scan/validate", s.scanner(s.validate))
	g.POST("/scan/admit", s.scanner(s.admit))
	g.GET("/scan/lookup", s.scanner(s.lookup))
	g.GET("/scan/history", s.scanner(s.history)).Bind(apis.Gzip())
	g.GET("/scan/offline-list", s.scanner(s.offlineList)).Bind(apis.Gzip())
	g.GET("/scan/entries", s.scanner(s.entries)).Bind(apis.Gzip())
	g.POST("/scan/offline-entries", s.scanner(s.offlineEntries))
}

func openNight(nights []Night) *Night {
	for i := range nights {
		if nights[i].IsOpen {
			return &nights[i]
		}
	}
	return nil
}

// isTonight: a night still counts as today's until 4 in the morning.
func (n *Night) isTonight(now time.Time) bool {
	start, err := parseIST(n.StartsAt)
	return err == nil && istDate(start) == istDate(now.Add(-4*time.Hour))
}

func (s *Server) scanState(*core.RequestEvent, *Caller) (any, error) {
	nights, err := loadNights(s.app.DB())
	if err != nil {
		return nil, err
	}
	list, active := []obj{}, any(nil)
	for i := range nights {
		list = append(list, nights[i].out())
	}
	if n := openNight(nights); n != nil {
		active = n.Key
	}
	return obj{"active_night_id": active, "nights": list}, nil
}

type scanInput struct {
	Token    string `json:"token"`
	PersonID string `json:"person_id"`
	LaneID   string `json:"lane_id"`
	ScanID   string `json:"scan_id"`
}

func (s *Server) validate(e *core.RequestEvent, me *Caller) (any, error) {
	in, err := body[scanInput](e)
	if err != nil {
		return nil, err
	}
	in.PersonID = ""
	return s.check(in, me)
}

func (s *Server) admit(e *core.RequestEvent, me *Caller) (any, error) {
	in, err := body[scanInput](e)
	if err != nil {
		return nil, err
	}
	if in.Token = ""; in.PersonID == "" {
		return nil, fail(400, "BAD_REQUEST", "Pick a person first.")
	}
	return s.check(in, me)
}

func validScanID(id string) bool { return len(id) >= 8 && len(id) <= 64 }

func findScan(db dbx.Builder, scanID string) (*savedScan, error) {
	return one[savedScan](db.Select("id", "person", "night", "result", "scanned_by", "sync_status", "input", "details").From("scans").Where(dbx.HashExp{"scan_id": scanID}))
}

// check decides one scan, in the order of plan_server2.md section 9.
func (s *Server) check(in scanInput, by *Caller) (any, error) {
	lane := laneIDs[in.LaneID]
	if lane == "" {
		return nil, fail(400, "BAD_LANE", "Pick a lane first.")
	}
	if !validScanID(in.ScanID) {
		return nil, fail(400, "BAD_REQUEST", "scan_id is missing.")
	}
	now := s.now()
	scan := &Scan{ID: in.ScanID, At: stamp(now), LaneID: in.LaneID, Via: "QR", ScannedBy: by.Name}
	input := in.Token
	if in.PersonID != "" {
		scan.Via, input = "LOOKUP", in.PersonID
	}

	// The slow part (checking the signature) is done before taking the database lock.
	qr := parseQR(in.Token)
	var personID string
	signed := false
	if in.PersonID != "" {
		personID = databaseID(in.PersonID)
	} else if qr != nil {
		p, err := one[Person](s.app.DB().Select("*").From("people").Where(dbx.HashExp{"id": databaseID(qr.id)}))
		if err != nil {
			return nil, err
		}
		if p != nil {
			personID, signed = p.ID, qr.signedBy(s.publicKey(p))
		}
	}

	var answer any = scan
	err := s.app.RunInTransaction(func(tx core.App) error {
		old, err := findScan(tx.DB(), in.ScanID)
		if err != nil {
			return err
		}
		if old != nil { // the phone didn't get our answer and asks again
			if old.Input != input || old.Details == "" {
				return fail(409, "SCAN_ID_USED", "Scan again.")
			}
			answer = json.RawMessage(old.Details)
			return nil
		}
		nights, err := loadNights(tx.DB())
		if err != nil {
			return err
		}
		night := openNight(nights)
		var who *Access
		decide := func(result, message string) error {
			scan.Result, scan.Message = result, message
			return saveScan(tx, scan, who, by, input, "")
		}
		if night == nil {
			return decide("NO_ACTIVE_PRONITE", "An admin has not opened a night for scanning.")
		}
		scan.Night = &night.Key
		if !night.isTonight(now) {
			return decide("GATES_CLOSED", night.Name+" is not tonight. Ask an admin to open the right night.")
		}
		if in.PersonID == "" {
			switch {
			case qr == nil:
				return decide("INVALID", "This is not an Ignus pass QR.")
			case !qr.fresh(now):
				return decide("EXPIRED", "This code is old (screenshot?). Ask them to open the app.")
			case !signed:
				return decide("INVALID", "Signature check failed.")
			}
		}
		if personID != "" {
			if who, err = loadAccess(tx.DB(), personID); err != nil {
				return err
			}
		}
		if who == nil {
			return decide("INVALID", "Unknown person.")
		}
		scan.Lane = ptr(who.Lane)
		switch {
		case who.Blocked:
			return decide("PASS_INACTIVE", "This pass is blocked.")
		case who.Pass != nil && who.Pass.Status == "PENDING" && who.Lane == "":
			return decide("NOT_ENTITLED", "Their pass is not paid yet.")
		case who.Lane == "":
			return decide("NOT_ENTITLED", "No pass.")
		case !slices.Contains(who.Nights, night.Key):
			return decide("NOT_ENTITLED", night.Name+" is not included in this pass.")
		case lane != "ANY" && lane != who.Lane:
			return decide("WRONG_LANE", "Send them to the "+who.Lane+" lane. Their entry has NOT been used.")
		}

		before, err := admissionOf(tx.DB(), who.ID, night.Key)
		if err != nil {
			return err
		}
		if before == nil {
			if err := addAdmission(tx, who, night.Key, in.LaneID, scan.At, in.ScanID); err != nil {
				return err
			}
		}
		if who.Lane == "VIP" && !night.VIPOnce {
			kind := "organising team"
			if who.Org == nil {
				kind = "guest"
			}
			return decide("VIP_ADMITTED", night.Name+" · "+kind)
		}
		if before != nil {
			scan.FirstAt, scan.FirstLaneID = before.At, before.LaneID
			return decide("ALREADY_ADMITTED", "Already entered "+night.Name+".")
		}
		return decide("ADMITTED", night.Name)
	})
	if err != nil {
		return nil, err
	}
	return answer, nil
}

func admissionOf(db dbx.Builder, person, night string) (*Admission, error) {
	return one[Admission](db.Select("person", "night", "lane", "lane_id", "at").From("admissions").Where(dbx.HashExp{"person": person, "night": night}))
}

// addAdmission saves the entry and the line that tells other phones about it. Always inside a transaction.
func addAdmission(tx core.App, who *Access, night, laneID, at, scanID string) error {
	if _, err := tx.DB().Insert("admissions", dbx.Params{"id": core.GenerateDefaultRandomId(), "person": who.ID, "night": night, "lane": who.Lane, "lane_id": laneID, "at": at, "scan_id": scanID}).Execute(); err != nil {
		return err
	}
	return addChange(tx, "in", who.ID, night, laneID, at)
}

func addChange(tx core.App, kind, person, night, laneID, at string) error {
	var last int64
	if err := tx.DB().Select("COALESCE(MAX(number), 0)").From("entry_changes").Row(&last); err != nil {
		return err
	}
	_, err := tx.DB().Insert("entry_changes", dbx.Params{"id": core.GenerateDefaultRandomId(), "number": last + 1, "type": kind, "person": person, "night": night, "lane_id": laneID, "at": at}).Execute()
	return err
}

// saveScan logs a scan. An offline answer may replace an earlier online refusal with the same scan_id.
func saveScan(tx core.App, scan *Scan, who *Access, by *Caller, input, syncStatus string) error {
	row := dbx.Params{
		"scan_id": scan.ID, "lane_id": scan.LaneID, "result": scan.Result, "message": scan.Message, "via": scan.Via, "scanned_by": by.ID, "scanned_by_name": by.Name,
		"at": scan.At, "first_at": scan.FirstAt, "first_lane_id": scan.FirstLaneID, "offline": scan.Offline, "sync_status": syncStatus, "input": input,
		"person": "", "night": "", "lane": "",
	}
	if who != nil {
		g := who.gate()
		scan.Person, row["person"] = &g, who.ID
	}
	if scan.Night != nil {
		row["night"] = *scan.Night
	}
	if scan.Lane != nil {
		row["lane"] = *scan.Lane
	}
	details, err := json.Marshal(scan)
	if err != nil {
		return err
	}
	row["details"] = string(details)
	old, err := findScan(tx.DB(), scan.ID)
	if err != nil {
		return err
	}
	if old != nil {
		_, err = tx.DB().Update("scans", row, dbx.HashExp{"id": old.ID}).Execute()
		return err
	}
	row["id"] = core.GenerateDefaultRandomId()
	_, err = tx.DB().Insert("scans", row).Execute()
	return err
}

// --- lookup and history --------------------------------------------------------------

// personOut is a person in a list for scanners and admins. admittedAt is for the open night.
func (a *Access) personOut(admittedAt string) obj {
	var roll any
	if strings.HasSuffix(a.Email, instiDomain) {
		roll = strings.ToUpper(strings.TrimSuffix(a.Email, instiDomain))
	}
	return obj{
		"id": publicID(a.ID), "name": a.Name, "ignus_id": a.IgnusID, "email": a.Email, "phone": a.Phone, "college": a.College, "roll_no": roll,
		"pass": a.Pass, "lane": orNull(a.Lane), "organiser": a.organiserOut(), "has_govt_id": a.HasGovtID, "has_college_id": a.HasCollegeID,
		"id_checked": a.IDChecked, "docs_required": a.DocsRequired, "blocked": a.Blocked, "blocked_reason": a.BlockedReason, "admitted_at": orNull(admittedAt),
	}
}

// contains is a search where % and _ are ordinary characters.
func contains(column, q string) dbx.Expression {
	param := "like_" + strings.ReplaceAll(column, ".", "_") + fmt.Sprint(len(q))
	return dbx.NewExp(column+" LIKE {:"+param+"} ESCAPE '\\'", dbx.Params{param: "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q) + "%"})
}

func digitsOf(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, s)
}

func (s *Server) lookup(e *core.RequestEvent, _ *Caller) (any, error) {
	q := strings.Join(strings.Fields(e.Request.URL.Query().Get("q")), " ")
	out := []obj{}
	if len(q) < 2 {
		return obj{"people": out}, nil
	}
	match := []dbx.Expression{contains("name", q), contains("ignus_id", q), contains("email", q), contains("phone", q)}
	if d := digitsOf(q); len(d) >= 10 { // "+91 90000 00001" and "09000000001" find 9000000001
		match = append(match, contains("phone", d[len(d)-10:]))
	}
	db := s.app.DB()
	var people []Person
	if err := db.Select("*").From("people").Where(dbx.Or(match...)).OrderBy("name", "id").Limit(20).All(&people); err != nil {
		return nil, err
	}
	nights, err := loadNights(db)
	if err != nil {
		return nil, err
	}
	night := openNight(nights)
	for i := range people {
		a, err := accessOf(db, &people[i], nights)
		if err != nil {
			return nil, err
		}
		at := ""
		if night != nil {
			x, err := admissionOf(db, a.ID, night.Key)
			if err != nil {
				return nil, err
			}
			if x != nil {
				at = x.At
			}
		}
		out = append(out, a.personOut(at))
	}
	return obj{"people": out}, nil
}

func scanList(q *dbx.SelectQuery) ([]json.RawMessage, error) {
	var rows []string
	if err := q.Column(&rows); err != nil {
		return nil, err
	}
	out := []json.RawMessage{}
	for _, r := range rows {
		if !json.Valid([]byte(r)) {
			return nil, errors.New("a saved scan is damaged")
		}
		out = append(out, json.RawMessage(r))
	}
	return out, nil
}

func (s *Server) history(_ *core.RequestEvent, me *Caller) (any, error) {
	list, err := scanList(s.app.DB().Select("details").From("scans").Where(dbx.HashExp{"scanned_by": me.ID}).OrderBy("at DESC", "rowid DESC").Limit(200))
	return obj{"scans": list}, err
}
