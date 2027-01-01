package branvil

import (
	"encoding/json/v2"

	"guildbotics/go/internal/base"
)

// placeFile holds the place that the secrets of the data directory are named
// by. The names are hashes, so they cannot tell a wrong old path from a code
// host without secrets. Backups leave it out: it is this machine's.
const placeFile = "place.json"

// placeRecord is where the data directory was last started or relocated to,
// and the place it came to it from.
type placeRecord struct {
	Place string `json:"place"`
	From  string `json:"from,omitempty"`
}

// PlaceError refuses an old path that the data directory was not at.
type PlaceError struct{ Places string }

func (e *PlaceError) Error() string { return "the data directory was at " + e.Places }

func (l Layout) place() (r placeRecord, err error) {
	path := l.path(placeFile)
	raw, found, err := base.ReadIfPresent(path)
	if err != nil || !found {
		return r, err
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return r, base.RecordDecodeError("", path, err)
	}
	return r, nil
}

// check refuses a move to next from a place other than the recorded one. At
// next already, the move may be a retry, or follow a start there: the place
// before it is right too.
func (r placeRecord) check(from, next string) error {
	if from == r.Place {
		return nil
	}
	places := r.Place
	if r.Place == next && r.From != "" {
		if from == r.From {
			return nil
		}
		places = r.From + ", " + places
	}
	return &PlaceError{places}
}

// move records next, unless the data directory is there already.
func (r placeRecord) move(dir Layout, next string) error {
	if r.Place == next {
		return nil
	}
	raw, err := json.Marshal(placeRecord{Place: next, From: r.Place})
	if err != nil {
		return err
	}
	return base.AtomicWrite(dir.path(placeFile), raw)
}
