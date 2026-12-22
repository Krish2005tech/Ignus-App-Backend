package main

import "time"

// India has one time zone and no daylight saving, so a fixed offset is always right.
var ist = time.FixedZone("IST", 5*3600+1800)

const (
	typedTime  = "2006-01-02 15:04"         // how admins type times in the dashboard
	storedTime = "2006-01-02T15:04:05.000Z" // UTC, sorts correctly as text
)

func parseIST(s string) (time.Time, error) { return time.ParseInLocation(typedTime, s, ist) }

// istToISO turns "2027-01-29 08:00" into "2027-01-29T08:00:00+05:30", or "" if it isn't a time.
func istToISO(s string) string {
	t, err := parseIST(s)
	if err != nil {
		return ""
	}
	return t.Format(time.RFC3339)
}

func stamp(t time.Time) string   { return t.UTC().Format(storedTime) }
func istDate(t time.Time) string { return t.In(ist).Format("2006-01-02") }
