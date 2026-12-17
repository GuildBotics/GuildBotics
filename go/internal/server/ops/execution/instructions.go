package execution

import (
	"cmp"
	"encoding/json/v2"
	"slices"
	"strings"
	"sync"

	"guildbotics/go/internal/observability"
)

// Instruction carries a chat event or an interactive member request.
type Instruction struct {
	Expired  <-chan struct{} `json:"-"`
	TurnDone <-chan struct{} `json:"-"`
	Ack      chan bool       `json:"-"`
	// Local projection of the source run, never part of the guest input.
	Closed     bool     `json:"-"`
	SaveReport bool     `json:"-"`
	SourceRun  string   `json:"-"`
	Reported   bool     `json:"-"`
	Owner      string   `json:"owner"`
	Kind       string   `json:"kind"`
	URL        string   `json:"url"`
	Receiver   string   `json:"receiver"`
	Service    string   `json:"service"`
	Channel    string   `json:"channel_id"`
	Thread     string   `json:"thread_id"`
	Event      string   `json:"event_id"`
	Author     string   `json:"author_id"`
	Position   string   `json:"position"`
	Text       string   `json:"text,omitzero"`
	Parts      []string `json:"parts,omitzero"`
}

// InstructionEvidence bounds each shared text without dropping the end of a message.
func InstructionEvidence(batch []Instruction) []Instruction {
	rows := slices.Clone(batch)
	for index, i := range rows {
		if len([]rune(i.Text)) > observability.MaxSharedTextChars {
			rows[index].Text = ""
			for part := range slices.Chunk([]rune(i.Text), observability.MaxSharedTextChars) {
				rows[index].Parts = append(rows[index].Parts, string(part))
			}
		}
	}
	return rows
}

func ReadInstructions(payload any) ([]Instruction, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	var batch []Instruction
	if err := json.Unmarshal(raw, &batch); err != nil {
		return nil, err
	}
	for n, i := range batch {
		if len(i.Parts) > 0 {
			batch[n].Text = strings.Join(i.Parts, "")
			batch[n].Parts = nil
		}
	}
	return batch, nil
}

func (i Instruction) Key() [7]string {
	return [7]string{i.Owner, i.Kind, i.URL, i.Service, i.Channel, i.Thread, i.Event}
}

func (i Instruction) Work(root string) WorkKey { return Item(root, i.Owner, i.Kind, i.URL) }

// The cache is only a projection. Source and destination run evidence survive restart.
type Instructions struct {
	mu      sync.Mutex
	changed chan struct{}
	root    string
	pending []Instruction
	seen    map[[7]string]bool
	sending map[WorkKey]bool
}

func (q *Instructions) load(root string) error {
	if q.root == root && q.seen != nil {
		return nil
	}
	records, err := observability.OpenRunStore(root).Records()
	if err != nil {
		return err
	}
	seen := map[[7]string]bool{}
	reported := map[[7]string]bool{}
	closed := map[[7]string]bool{}
	var pending []Instruction
	for _, record := range records {
		for _, v := range record.ProviderEvidence {
			e, _ := v.(map[string]any)
			switch e["type"] {
			case "work_instruction", "instruction_delivered", "instruction_reported", "instruction_closed":
				batch, err := ReadInstructions(e["payload"])
				if err != nil {
					return err
				}
				for _, i := range batch {
					switch e["type"] {
					case "work_instruction":
						i.SourceRun = record.RunID
						pending = append(pending, i)
					case "instruction_closed":
						closed[i.Key()] = true
					case "instruction_reported":
						reported[i.Key()] = true
					default:
						seen[i.Key()] = true
					}
				}
			}
		}
	}
	q.root, q.seen, q.pending = root, seen, nil
	for n, i := range pending {
		pending[n].Reported = reported[i.Key()]
		pending[n].Closed = closed[i.Key()]
		if pending[n].Closed && pending[n].Reported {
			seen[i.Key()] = true
		}
	}
	q.add(pending)
	return nil
}

func (q *Instructions) add(batch []Instruction) {
	for _, i := range batch {
		if !q.seen[i.Key()] {
			q.pending = append(q.pending, i)
			q.seen[i.Key()] = true
		}
	}
	slices.SortStableFunc(q.pending, func(a, b Instruction) int { return cmp.Compare(a.Position, b.Position) })
}

func (q *Instructions) Enqueue(root string, batch []Instruction, save func([]Instruction) error) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if err := q.load(root); err != nil {
		return err
	}
	batch = slices.DeleteFunc(batch, func(i Instruction) bool { return q.seen[i.Key()] })
	if len(batch) == 0 {
		return nil
	}
	if err := save(batch); err != nil {
		return err
	}
	q.add(batch)
	if q.changed != nil {
		close(q.changed)
		q.changed = nil
	}
	return nil
}

func (q *Instructions) Pending(root, owner string) ([]Instruction, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if err := q.load(root); err != nil {
		return nil, err
	}
	var out []Instruction
	for _, i := range q.pending {
		if i.Ack == nil && i.Owner == owner && !q.sending[i.Work(root)] {
			out = append(out, i)
		}
	}
	return out, nil
}

// Reserve the oldest outstanding input until the provider answers.
func (q *Instructions) Take(key WorkKey) []Instruction {
	q.mu.Lock()
	defer q.mu.Unlock()

	if q.sending[key] {
		return nil
	}
	var batch []Instruction
	for _, i := range q.pending {
		if !i.Closed && i.Work(q.root) == key && i.Ack == nil {
			batch = append(batch, i)
		}
	}
	if len(batch) > 0 {
		if q.sending == nil {
			q.sending = map[WorkKey]bool{}
		}
		q.sending[key] = true
	}
	return batch
}

func (q *Instructions) Finish(key WorkKey, batch []Instruction, delivered bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.sending, key)
	if len(batch) == 1 && batch[0].Ack != nil {
		batch[0].Ack <- delivered
		delete(q.seen, batch[0].Key())
		return
	}
	if delivered {
		q.pending = slices.DeleteFunc(q.pending, func(i Instruction) bool {
			return slices.ContainsFunc(batch, func(row Instruction) bool { return i.Key() == row.Key() })
		})
	}
}

// NextInstruction subscribes and checks the admitted run's claims atomically
// with respect to newly queued messages. An offer lasts until ack or turn end.
func (b *Boundary) NextInstruction(id string, done <-chan struct{}) ([]Instruction, <-chan struct{}) {
	q := &b.Instructions
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.changed == nil {
		q.changed = make(chan struct{})
	}
	for n, i := range q.pending {
		select {
		case <-i.Expired:
			continue
		default:
		}
		key := i.Work(q.root)
		if !i.Closed && (i.Ack == nil || i.TurnDone == done) && !q.sending[key] && b.Owns(id, key) {
			if q.sending == nil {
				q.sending = map[WorkKey]bool{}
			}
			q.sending[key] = true
			// Taking a one-shot offer and withdrawing it are mutually exclusive.
			if i.Ack != nil {
				q.pending = slices.Delete(q.pending, n, n+1)
			}
			return []Instruction{i}, nil
		}
	}
	return nil, q.changed
}

// UpdateNotice tracks notice retries without releasing a provider reservation.
func (q *Instructions) UpdateNotice(i Instruction) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for n, row := range q.pending {
		if row.Key() == i.Key() {
			if i.Closed && i.Reported {
				q.pending = slices.Delete(q.pending, n, n+1)
			} else {
				q.pending[n] = i
			}
			return
		}
	}
}

func (b *Boundary) WorkHolder(key WorkKey) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.work[key]
}

func (q *Instructions) Withdraw(i Instruction) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	n := slices.IndexFunc(q.pending, func(row Instruction) bool { return row.Ack == i.Ack })
	if n < 0 {
		return false
	}
	q.pending = slices.Delete(q.pending, n, n+1)
	delete(q.seen, i.Key())
	return true
}
