package auth

import (
	"net/http"
	"time"

	"guildbotics/go/internal/protocol"
)

type Schedule struct {
	Minutes int
	Daily   string
}
type BackupState struct {
	Since, Light, Full, Failed time.Time
	Reason                     string
	Destination                protocol.BackupDestination
	Pending                    string
	// Reserve each slot before creating its archive, even if no report arrives.
	LightAttempt time.Time `json:",omitzero"`
	FullAttempt  time.Time `json:",omitzero"`
}

func (a *Auth) Schedule() Schedule {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.records.Schedule.defaults()
}

func (s Schedule) defaults() Schedule {
	if s.Minutes == 0 {
		return Schedule{60, "21:00"}
	}
	return s
}

func (a *Auth) SetSchedule(s Schedule) error {
	if _, err := time.Parse("15:04", s.Daily); err != nil || len(s.Daily) != 5 || s.Minutes < 1 || s.Minutes > 1440 {
		return ErrApplication
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	r := a.records.clone()
	r.Schedule = s
	return a.save(r)
}

func (a *Auth) BackupToken(gen string) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.permits(gen, Backup) {
		return "", ErrApplication
	}
	id, digest, text := newToken()
	r := a.records.clone()
	r.Tokens[id] = token{"backup:" + gen, digest, iso(a.now())}
	return text, a.save(r)
}

func (a *Auth) BackupGeneration(h http.Header) string {
	g := a.generation(h, "backup:")
	if a.Allows(g, Backup) {
		return g
	}
	return ""
}

// warning is computed for display only. Keep the most recent failure on disk.
func (b BackupState) warning(now time.Time, s Schedule) string {
	if b.Reason != "" && !b.Failed.Before(b.Full) && !b.Failed.Before(b.Light) {
		return b.Reason
	}
	late := func(last time.Time, interval time.Duration) bool {
		if last.IsZero() {
			last = b.Since
		}
		return now.Sub(last) > 2*interval
	}
	if late(b.Light, time.Duration(s.Minutes)*time.Minute) || late(b.Full, 24*time.Hour) {
		return "late"
	}
	return ""
}

func (s Schedule) due(b BackupState, now time.Time) string {
	clock, _ := time.Parse("15:04", s.Daily)
	at := time.Date(now.Year(), now.Month(), now.Day(), clock.Hour(), clock.Minute(), 0, 0, now.Location())
	if now.Before(at) {
		at = at.AddDate(0, 0, -1)
	}
	if !at.Before(b.Since) && b.Full.Before(at) && b.FullAttempt.Before(at) {
		return "full"
	}
	interval := time.Duration(s.Minutes) * time.Minute
	if now.Sub(b.Light) >= interval && now.Sub(b.LightAttempt) >= interval {
		return "light"
	}
	return ""
}

// A pull remains unconfirmed until the receiver atomically installs its generation.
func (a *Auth) Transfer(gen string, q protocol.BackupRequest) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.permits(gen, Backup) {
		return "", ErrApplication
	}
	for _, m := range a.records.Machines {
		if m.Generation != gen {
			continue
		}
		if m.BackupState == nil {
			return "", ErrApplication
		}
		b := *m.BackupState
		now := a.now()
		if q.Result != "" {
			if b.Pending == "" || q.Kind != b.Pending {
				return "", ErrApplication
			}
			switch q.Result {
			case "ok":
				if q.Kind == "light" {
					b.Light = now
				} else {
					b.Full = now
				}
			case "write", "stream", "create":
				b.Failed = now
				b.Reason = q.Result
			default:
				return "", ErrApplication
			}
			b.Pending = ""
		} else {
			if !q.Destination.Valid() {
				return "", ErrApplication
			}
			kind := a.records.Schedule.defaults().due(b, now)
			if b.Pending != "" {
				b.Reason = "stream"
				b.Failed = now
			} else if kind == "" && b.Destination == q.Destination {
				return "", nil
			}
			b.Destination = q.Destination
			b.Pending = kind
			switch kind {
			case "full":
				b.FullAttempt = now
			case "light":
				b.LightAttempt = now
			}
		}
		m.BackupState = &b
		return b.Pending, a.replaceMachine(m)
	}
	return "", ErrApplication
}
