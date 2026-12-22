package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// --- who may enter ----------------------------------------------------------------------

// listCache keeps the offline list ready. It is rebuilt at most every 20 seconds.
type listCache struct {
	mu      sync.Mutex
	built   time.Time
	version string
	people  json.RawMessage
	keys    map[string]string // "id|qr_version" → public key
}

const listEvery = 20 * time.Second

func (s *Server) offlineList(e *core.RequestEvent, _ *Caller) (any, error) {
	if s.festOver() {
		return nil, fail(403, "FEST_OVER", "Ignus 2027 is over.")
	}
	version, people, err := s.currentList()
	if err != nil {
		return nil, err
	}
	if e.Request.URL.Query().Get("since") == version {
		return obj{"unchanged": true, "version": version}, nil
	}
	return obj{"version": version, "people": people}, nil
}

func (s *Server) currentList() (string, json.RawMessage, error) {
	c := &s.list
	c.mu.Lock()
	defer c.mu.Unlock()
	now := s.now()
	if c.people != nil && now.Sub(c.built) < listEvery && !now.Before(c.built) {
		return c.version, c.people, nil
	}
	all, err := loadEveryone(s.app.DB())
	if err != nil {
		return "", nil, err
	}
	type item struct {
		gate
		Key    string   `json:"key"`
		Lane   string   `json:"lane"`
		Nights []string `json:"nights"`
	}
	list, keys := []item{}, map[string]string{}
	for _, a := range all {
		if a.Lane == "" {
			continue
		}
		k := fmt.Sprintf("%s|%d", a.ID, a.QRVersion)
		if keys[k] = c.keys[k]; keys[k] == "" {
			keys[k] = base64.StdEncoding.EncodeToString(s.publicKey(a.Person))
		}
		list = append(list, item{a.gate(), keys[k], a.Lane, a.Nights})
	}
	data, err := json.Marshal(list)
	if err != nil {
		return "", nil, err
	}
	sum := sha256.Sum256(data)
	c.built, c.version, c.people, c.keys = now, hex.EncodeToString(sum[:8]), data, keys
	return c.version, c.people, nil
}

// --- who has entered ----------------------------------------------------------------------

type change struct {
	Number int64  `db:"number" json:"-"`
	Type   string `db:"type" json:"type"`
	Person string `db:"person" json:"person_id"`
	Night  string `db:"night" json:"night_id"`
	LaneID string `db:"lane_id" json:"lane_id"`
	At     string `db:"at" json:"at"`
}

// entries returns every change after the cursor "<database label>:<number>".
func (s *Server) entries(e *core.RequestEvent, _ *Caller) (any, error) {
	var label string
	if err := s.app.DB().Select("value").From("server_state").Where(dbx.HashExp{"key": "database_label"}).Row(&label); err != nil {
		return nil, err
	}
	var last int64
	if err := s.app.DB().Select("COALESCE(MAX(number), 0)").From("entry_changes").Row(&last); err != nil {
		return nil, err
	}
	from, number, _ := strings.Cut(e.Request.URL.Query().Get("since"), ":")
	since, err := strconv.ParseInt(number, 10, 64)
	known := err == nil && from == label && since >= 0 && since <= last
	if !known {
		since = 0
	}
	changes := []change{}
	if err := s.app.DB().Select("number", "type", "person", "night", "lane_id", "at").From("entry_changes").Where(dbx.NewExp("number > {:n}", dbx.Params{"n": since})).OrderBy("number").All(&changes); err != nil {
		return nil, err
	}
	for i := range changes {
		since = changes[i].Number
		changes[i].Person = publicID(changes[i].Person)
	}
	return obj{"cursor": fmt.Sprintf("%s:%d", label, since), "reset": !known, "changes": changes}, nil
}

// --- entries made while a phone was offline --------------------------------------------------

type offlineEntry struct {
	ScanID   string `json:"scan_id"`
	PersonID string `json:"person_id"`
	NightID  string `json:"night_id"`
	LaneID   string `json:"lane_id"`
	At       string `json:"at"`
	Via      string `json:"via"`
	Token    string `json:"token"`
}

func (s *Server) offlineEntries(e *core.RequestEvent, me *Caller) (any, error) {
	in, err := body[struct {
		Entries []offlineEntry `json:"entries"`
	}](e)
	if err != nil {
		return nil, err
	}
	if len(in.Entries) > 100 {
		return nil, fail(400, "TOO_MANY", "Send at most 100 entries at a time.")
	}
	results := []obj{}
	for _, x := range in.Entries {
		status, err := s.takeOffline(x, me)
		if err != nil {
			return nil, err // the phone sends the whole batch again, which changes nothing twice
		}
		results = append(results, obj{"scan_id": x.ScanID, "status": status})
	}
	return obj{"results": results}, nil
}

const (
	accepted  = "ACCEPTED"
	duplicate = "DUPLICATE"
	rejected  = "REJECTED"
)

func (s *Server) takeOffline(x offlineEntry, by *Caller) (status string, err error) {
	if !validScanID(x.ScanID) {
		return rejected, nil
	}
	personID := databaseID(x.PersonID)
	at, errAt := time.Parse(time.RFC3339, x.At)
	genuine := errAt == nil && !at.After(s.now().Add(time.Minute)) && laneIDs[x.LaneID] != ""
	input := x.PersonID
	if x.Token != "" {
		input = x.Token
		p, err := one[Person](s.app.DB().Select("*").From("people").Where(dbx.HashExp{"id": personID}))
		if err != nil {
			return "", err
		}
		qr := parseQR(x.Token)
		// Checked against the time of the scan, not the time of this upload.
		genuine = genuine && qr != nil && p != nil && databaseID(qr.id) == p.ID && qr.fresh(at) && qr.signedBy(s.publicKey(p))
	}

	err = s.app.RunInTransaction(func(tx core.App) error {
		old, err := findScan(tx.DB(), x.ScanID)
		if err != nil {
			return err
		}
		if old != nil {
			if old.SyncStatus != "" { // sent before
				status = old.SyncStatus
				return nil
			}
			same := old.Person == personID && old.Night == x.NightID
			if same && (old.Result == "ADMITTED" || old.Result == "VIP_ADMITTED") { // decided online, but the reply got lost
				status = accepted
				return nil
			}
			if old.Person != "" && !same {
				status = rejected
				return nil
			}
		}
		who, err := loadAccess(tx.DB(), personID)
		if err != nil {
			return err
		}
		night, err := one[Night](tx.DB().Select("*").From("nights").Where(dbx.HashExp{"key": x.NightID}))
		if err != nil {
			return err
		}
		via := "QR"
		if x.Token == "" {
			via = "LOOKUP"
		}
		scan := &Scan{ID: x.ScanID, At: stamp(at), LaneID: x.LaneID, Via: via, ScannedBy: by.Name, Offline: true, Message: "Checked offline"}
		if night != nil {
			scan.Night = &night.Key
		}
		if !genuine || who == nil || night == nil {
			status = rejected
			if errAt != nil {
				scan.At = stamp(s.now())
			}
			scan.Result, scan.Message = "INVALID", "An offline phone sent this, but it is not a real pass."
			return saveScan(tx, scan, who, by, input, status)
		}

		scan.Lane = ptr(who.Lane)
		vip := who.Lane == "VIP" && !night.VIPOnce
		before, err := admissionOf(tx.DB(), who.ID, night.Key)
		if err != nil {
			return err
		}
		// An admin gave them a new entry after this scan. The scan belongs to the entry before that,
		// so it must not use up the new one.
		readmitted, err := one[Admission](tx.DB().Select("lane_id", "at").From("entry_changes").
			Where(dbx.And(dbx.HashExp{"person": who.ID, "night": night.Key, "type": "in"},
				dbx.NewExp("number < (SELECT MIN(o.number) FROM entry_changes o WHERE o.type = 'out' AND o.person = {:p} AND o.night = {:n} AND o.at > {:at})", dbx.Params{"p": who.ID, "n": night.Key, "at": scan.At}))).
			OrderBy("number DESC"))
		if err != nil {
			return err
		}
		if readmitted != nil {
			before = readmitted
		} else if before == nil {
			// They are already inside, so this is saved even if the pass was blocked meanwhile.
			if err := addAdmission(tx, who, night.Key, x.LaneID, scan.At, x.ScanID); err != nil {
				return err
			}
		}
		switch {
		case before != nil && !vip:
			status, scan.Result = duplicate, "ALREADY_ADMITTED"
			scan.FirstAt, scan.FirstLaneID = before.At, before.LaneID
		case !slices.Contains(who.Nights, night.Key):
			status, scan.Result, scan.Message = rejected, "ADMITTED", "Let in offline, but the pass is blocked or not valid for this night."
		case vip:
			status, scan.Result = accepted, "VIP_ADMITTED"
		default:
			status, scan.Result = accepted, "ADMITTED"
		}
		return saveScan(tx, scan, who, by, input, status)
	})
	return status, err
}
