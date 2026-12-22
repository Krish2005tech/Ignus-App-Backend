package main

import (
	"slices"
	"strings"

	"ganigeorgiev.com/pocketbase/dbx"
)

// Every rule about who gets what lives in this file (plan_server2.md section 6).

type Person struct {
	ID            string `db:"id"`
	Email         string `db:"email"`
	Name          string `db:"name"`
	IgnusID       string `db:"ignus_id"`
	Phone         string `db:"phone"`
	College       string `db:"college"`
	PassName      string `db:"pass_name"`
	PassPaid      bool   `db:"pass_paid"`
	PassGold      bool   `db:"pass_gold"`
	HasGovtID     bool   `db:"has_govt_id"`
	HasCollegeID  bool   `db:"has_college_id"`
	IDChecked     bool   `db:"id_checked"`
	Blocked       bool   `db:"blocked"`
	BlockedReason string `db:"blocked_reason"`
	QRVersion     int    `db:"qr_version"`
	InWebsite     bool   `db:"in_website"` // has a website account with a verified email
	MissedLists   int    `db:"missed_lists"`
	SyncedAt      string `db:"synced_at"`
}

type Organiser struct {
	ID      string `db:"id" json:"id"`
	Name    string `db:"name" json:"name"`
	RollNo  string `db:"roll_no" json:"roll_no"`
	Email   string `db:"email" json:"email"`
	Phone   string `db:"phone" json:"phone"`
	Team    string `db:"team" json:"team"`
	VIPLane bool   `db:"vip_lane" json:"vip_lane"`
	CanScan bool   `db:"can_scan" json:"can_scan"`
	IsAdmin bool   `db:"is_admin" json:"is_admin"`
	Active  bool   `db:"active" json:"active"`
	Source  string `db:"source" json:"source"`
	AddedAt string `db:"added_at" json:"added_at"`
}

type Guest struct {
	Person string `db:"person"`
	Lane   string `db:"lane"`
	Nights string `db:"nights"`
}

type Night struct {
	ID       string `db:"id"`
	Key      string `db:"key"`
	Name     string `db:"name"`
	Subtitle string `db:"subtitle"`
	StartsAt string `db:"starts_at"`
	EndsAt   string `db:"ends_at"`
	Tiers    string `db:"tiers"`
	VIPOnce  bool   `db:"vip_single_entry"`
	IsOpen   bool   `db:"is_open"`
}

type Pass struct {
	Name   string `json:"name"`
	Tier   string `json:"tier"`
	Metal  string `json:"metal"`
	Status string `json:"status"` // ACTIVE, PENDING or REVOKED
}

const instiDomain = "@iitj.ac.in"

var passTiers = []string{"IMPERIAL", "EXECUTIVE", "ROYAL", "PRONITE"}

// tierOf reads the tier from the website's pass name, e.g. "Gold Pronite Pass" → PRONITE.
// A name it doesn't know gives "", and such a pass gives nothing.
func tierOf(name string) string {
	found := ""
	for _, t := range passTiers {
		if strings.Contains(strings.ToUpper(name), t) {
			if found != "" {
				return ""
			}
			found = t
		}
	}
	return found
}

func splitList(s string) []string {
	out := []string{}
	for _, x := range strings.Split(s, ",") {
		if x = strings.ToUpper(strings.TrimSpace(x)); x != "" {
			out = append(out, x)
		}
	}
	return out
}

// Access is a person together with everything they may do.
type Access struct {
	*Person
	Org           *Organiser // only while active
	Pass          *Pass
	Lane          string // GOLD, SILVER, VIP, or "" for no entry
	Nights        []string
	Meals         bool
	Accommodation bool
	DocsRequired  bool
	Unlocked      bool // IDs uploaded, or not needed
}

func (a *Access) Insti() bool { return a.InWebsite && strings.HasSuffix(a.Email, instiDomain) }

func judge(p *Person, org *Organiser, guest *Guest, nights []Night) *Access {
	a := &Access{Person: p, Nights: []string{}}
	if org != nil && org.Active && p.InWebsite { // matched by verified email only
		a.Org = org
	}

	metal := "SILVER"
	if p.PassGold {
		metal = "GOLD"
	}
	tier := ""
	if p.InWebsite {
		tier = tierOf(p.PassName)
	}
	switch { // first match wins
	case tier != "" && p.PassPaid:
		a.Pass = &Pass{p.PassName, tier, metal, "ACTIVE"}
	case guest != nil:
		a.Pass = &Pass{"Guest Pass", "GUEST", guest.Lane, "ACTIVE"}
	case a.Insti():
		a.Pass = &Pass{"Institute Gold", "INSTITUTE", "GOLD", "ACTIVE"}
	case tier != "":
		a.Pass = &Pass{p.PassName, tier, metal, "PENDING"}
	}
	isGuest := a.Pass != nil && a.Pass.Tier == "GUEST"
	a.DocsRequired = !a.Insti() && a.Org == nil && !isGuest
	a.Unlocked = !a.DocsRequired || (p.HasGovtID && p.HasCollegeID)

	if p.Blocked {
		if a.Pass != nil {
			a.Pass.Status = "REVOKED"
		}
		return a
	}
	active := a.Pass != nil && a.Pass.Status == "ACTIVE"
	if active {
		a.Lane = a.Pass.Metal
		a.Meals = a.Pass.Tier == "IMPERIAL" || a.Pass.Tier == "EXECUTIVE"
		a.Accommodation = a.Meals
	}
	vipOrganiser := a.Org != nil && a.Org.VIPLane
	if vipOrganiser {
		a.Lane = "VIP"
	}
	for _, n := range nights {
		switch {
		case vipOrganiser,
			active && isGuest && slices.Contains(splitList(guest.Nights), n.Key),
			active && !isGuest && slices.Contains(splitList(n.Tiers), a.Pass.Tier):
			a.Nights = append(a.Nights, n.Key)
		}
	}
	return a
}

// wifiBlocker says why this person gets no Wi-Fi login, or "" if they may have one.
func (a *Access) wifiBlocker() string {
	switch {
	case a.Insti() || a.Org != nil || (a.Pass != nil && a.Pass.Tier == "GUEST"):
		return "NOT_ELIGIBLE"
	case a.Pass == nil || a.Pass.Status != "ACTIVE":
		return "NO_PASS"
	case !a.Unlocked:
		return "DOCS_REQUIRED"
	}
	return ""
}

// --- reading from the database -----------------------------------------------------

// Our ids go into the QR, which allows only capitals, digits and "-". PocketBase ids are lower case.
func publicID(id string) string   { return strings.ToUpper(id) }
func databaseID(id string) string { return strings.ToLower(strings.TrimSpace(id)) }

func loadNights(db dbx.Builder) ([]Night, error) {
	var out []Night
	return out, db.Select("*").From("nights").OrderBy("position", "starts_at").All(&out)
}

// one reads a single row, or returns nil if there is none.
func one[T any](q *dbx.SelectQuery) (*T, error) {
	var rows []T
	if err := q.Limit(1).All(&rows); err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rows[0], nil
}

func loadAccess(db dbx.Builder, personID string) (*Access, error) {
	p, err := one[Person](db.Select("*").From("people").Where(dbx.HashExp{"id": personID}))
	if err != nil || p == nil {
		return nil, err
	}
	nights, err := loadNights(db)
	if err != nil {
		return nil, err
	}
	return accessOf(db, p, nights)
}

func accessOf(db dbx.Builder, p *Person, nights []Night) (*Access, error) {
	var org *Organiser
	var err error
	if p.Email != "" {
		if org, err = one[Organiser](db.Select("*").From("organisers").Where(dbx.HashExp{"email": p.Email})); err != nil {
			return nil, err
		}
	}
	guest, err := one[Guest](db.Select("*").From("guest_passes").Where(dbx.HashExp{"person": p.ID}))
	if err != nil {
		return nil, err
	}
	return judge(p, org, guest, nights), nil
}

// loadEveryone judges all people with four queries.
func loadEveryone(db dbx.Builder) ([]*Access, error) {
	var people []Person
	var orgs []Organiser
	var guests []Guest
	if err := db.Select("*").From("people").OrderBy("name", "id").All(&people); err != nil {
		return nil, err
	}
	if err := db.Select("*").From("organisers").All(&orgs); err != nil {
		return nil, err
	}
	if err := db.Select("*").From("guest_passes").All(&guests); err != nil {
		return nil, err
	}
	nights, err := loadNights(db)
	if err != nil {
		return nil, err
	}
	byEmail, byPerson := map[string]*Organiser{}, map[string]*Guest{}
	for i := range orgs {
		byEmail[orgs[i].Email] = &orgs[i]
	}
	for i := range guests {
		byPerson[guests[i].Person] = &guests[i]
	}
	out := make([]*Access, len(people))
	for i := range people {
		p := &people[i]
		var org *Organiser
		if p.Email != "" {
			org = byEmail[p.Email]
		}
		out[i] = judge(p, org, byPerson[p.ID], nights)
	}
	return out, nil
}

// --- shapes for the app (field names: frontend/API.md) --------------------------------

func orNull(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (a *Access) organiserOut() any {
	if a.Org == nil {
		return nil
	}
	o := a.Org
	return obj{"id": o.ID, "team": o.Team, "vip_lane": o.VIPLane, "can_scan": o.CanScan, "is_admin": o.IsAdmin}
}

func (a *Access) team() any {
	if a.Org == nil {
		return nil
	}
	return orNull(a.Org.Team)
}

func (n *Night) out() obj {
	return obj{"id": n.Key, "name": n.Name, "subtitle": n.Subtitle, "starts_at": istToISO(n.StartsAt), "ends_at": istToISO(n.EndsAt), "vip_single_entry": n.VIPOnce}
}
