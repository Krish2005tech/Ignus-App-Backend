package main

import (
	"bufio"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"
)

// Config holds every setting from .env (see .env.example).
type Config struct {
	WebsiteURL     string
	PeopleKey      string
	ServerKey      []byte
	Origins        []string
	ExportPassword string
	SessionUntil   time.Time
	FestOverAt     time.Time
	ClockShift     time.Duration // local testing only
}

// loadDotEnv reads NAME=value lines. Real environment variables win.
func loadDotEnv(path string) error {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(strings.TrimPrefix(sc.Text(), "\ufeff"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		name, value = strings.TrimSpace(name), strings.Trim(strings.TrimSpace(value), `"'`)
		if _, set := os.LookupEnv(name); !set {
			os.Setenv(name, value)
		}
	}
	return sc.Err()
}

// loadConfig checks everything and reports all problems at once.
func loadConfig() (*Config, error) {
	var bad []string
	get := func(name string) string { return strings.TrimSpace(os.Getenv(name)) }
	when := func(name, fallback string) time.Time {
		v := get(name)
		if v == "" {
			v = fallback
		}
		t, err := parseIST(v)
		if err != nil {
			bad = append(bad, name+` must look like "2027-02-10 00:00"`)
		}
		return t
	}

	c := &Config{
		WebsiteURL:     strings.TrimRight(get("WEBSITE_API_URL"), "/"),
		PeopleKey:      get("WEBSITE_PEOPLE_KEY"),
		ServerKey:      []byte(get("SERVER_KEY")),
		ExportPassword: get("AUDIT_EXPORT_PASSWORD"),
		SessionUntil:   when("SESSION_UNTIL", "2027-02-10 00:00"),
		FestOverAt:     when("FEST_OVER_AT", "2027-02-02 00:00"),
	}
	local := false
	if u, err := url.Parse(c.WebsiteURL); err != nil || u.Host == "" {
		bad = append(bad, "WEBSITE_API_URL is missing or not an address")
	} else {
		local = u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1"
		if u.Scheme != "https" && !local {
			bad = append(bad, "WEBSITE_API_URL must start with https://")
		}
	}
	if len(c.ServerKey) < 32 {
		bad = append(bad, "SERVER_KEY must have at least 32 characters (make one with: server2 new-key)")
	}
	if len(c.ExportPassword) < 10 {
		bad = append(bad, "AUDIT_EXPORT_PASSWORD must have at least 10 characters")
	}
	for _, o := range strings.Split(get("APP_ORIGINS"), ",") {
		if o = strings.TrimRight(strings.TrimSpace(o), "/"); o != "" {
			c.Origins = append(c.Origins, o)
		}
	}
	if len(c.Origins) == 0 {
		bad = append(bad, "APP_ORIGINS is missing (the Android app is https://localhost)")
	}
	if v := get("DEV_NOW"); v != "" {
		t, err := parseIST(v)
		switch {
		case err != nil:
			bad = append(bad, `DEV_NOW must look like "2027-01-30 20:00"`)
		case !local:
			bad = append(bad, "DEV_NOW is for local testing only: remove it")
		default:
			c.ClockShift = time.Until(t)
		}
	}
	if len(bad) > 0 {
		return nil, fmt.Errorf("fix these settings in .env:\n  - %s", strings.Join(bad, "\n  - "))
	}
	return c, nil
}
