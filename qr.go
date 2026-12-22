package main

import (
	"crypto/ed25519"
	"encoding/base32"
	"encoding/base64"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// QR text: IG2.<id>.<window>.<signature>, new every 15 seconds. The app's side is src/lib/qr.js.
// Each person has their own Ed25519 key, calculated from SERVER_KEY and never stored.

const windowSeconds = 15

var (
	b32     = base32.StdEncoding.WithPadding(base32.NoPadding)
	qrShape = regexp.MustCompile(`^IG2\.([A-Z0-9-]{1,36})\.(\d{1,12})\.([A-Z2-7]{103})$`)
)

func (s *Server) privateKey(p *Person) ed25519.PrivateKey {
	return ed25519.NewKeyFromSeed(s.mac("qr", fmt.Sprintf("%s|%d", p.ID, p.QRVersion)))
}

func (s *Server) publicKey(p *Person) ed25519.PublicKey {
	return s.privateKey(p).Public().(ed25519.PublicKey)
}

type qrCode struct {
	id     string // as in the QR, in capitals
	window int64
	sig    []byte
}

func parseQR(text string) *qrCode {
	m := qrShape.FindStringSubmatch(strings.TrimSpace(text))
	if m == nil {
		return nil
	}
	window, err := strconv.ParseInt(m[2], 10, 64)
	sig, err2 := b32.DecodeString(m[3])
	// Only one spelling of a code is allowed, so a slightly changed copy is refused.
	if err != nil || err2 != nil || strconv.FormatInt(window, 10) != m[2] || b32.EncodeToString(sig) != m[3] {
		return nil
	}
	return &qrCode{m[1], window, sig}
}

// fresh allows one window either side, for slow scans and small clock differences.
func (q *qrCode) fresh(at time.Time) bool {
	d := q.window - at.Unix()/windowSeconds
	return d >= -1 && d <= 1
}

func (q *qrCode) signedBy(key ed25519.PublicKey) bool {
	return ed25519.Verify(key, fmt.Appendf(nil, "IG2|%s|%d", q.id, q.window), q.sig)
}

// qrSecret always returns the same key. After a 403 the app deletes its saved QR.
func (s *Server) qrSecret(_ *core.RequestEvent, me *Caller) (any, error) {
	switch {
	case s.festOver():
		return nil, fail(403, "FEST_OVER", "Ignus 2027 is over.")
	case me.Lane == "":
		return nil, fail(403, "PASS_INACTIVE", "No active pass.")
	case !me.Unlocked:
		return nil, fail(403, "DOCS_REQUIRED", "Upload both IDs first.")
	}
	return obj{"id": publicID(me.ID), "secret": base64.StdEncoding.EncodeToString(s.privateKey(me.Person).Seed())}, nil
}
