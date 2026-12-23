package memory

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
)

// ParseJSON decodes the first JSON value of type matching v found in an LLM
// reply. It tolerates code fences, leading prose and trailing text. v should
// be a pointer to a struct, map or slice.
func ParseJSON(reply string, v any) error {
	s := strings.TrimSpace(reply)
	// Prefer the content of a fenced block when present.
	if i := strings.Index(s, "```"); i >= 0 {
		rest := s[i+3:]
		if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
			rest = rest[nl+1:]
		}
		if j := strings.Index(rest, "```"); j >= 0 {
			if err := decodeFirst(rest[:j], v); err == nil {
				return nil
			}
		}
	}
	return decodeFirst(s, v)
}

// decodeFirst tries every '{' or '[' position in order and decodes the first
// complete JSON value that unmarshals into v.
func decodeFirst(s string, v any) error {
	var lastErr error = errors.New("memory: no JSON found in model reply")
	for i := 0; i < len(s); i++ {
		if s[i] != '{' && s[i] != '[' {
			continue
		}
		dec := json.NewDecoder(bytes.NewReader([]byte(s[i:])))
		dec.UseNumber()
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			lastErr = err
			continue
		}
		if err := json.Unmarshal(raw, v); err != nil {
			lastErr = err
			continue
		}
		return nil
	}
	return lastErr
}

// extractedFacts is the reply of the extraction prompt. It also accepts a
// bare list of strings or objects.
type extractedFacts struct {
	Facts []extractedFact `json:"facts"`
}

type extractedFact struct {
	Text       string   `json:"text"`
	Categories []string `json:"categories"`
	Importance float64  `json:"importance"`
}

func (f *extractedFact) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		f.Text = s
		return nil
	}
	type plain struct {
		Text       string          `json:"text"`
		Fact       string          `json:"fact"`
		Categories json.RawMessage `json:"categories"`
		Category   string          `json:"category"`
		Importance json.RawMessage `json:"importance"`
	}
	var p plain
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	f.Text = p.Text
	if f.Text == "" {
		f.Text = p.Fact
	}
	if len(p.Categories) > 0 {
		var list []string
		if json.Unmarshal(p.Categories, &list) != nil {
			var one string
			if json.Unmarshal(p.Categories, &one) == nil && one != "" {
				list = []string{one}
			}
		}
		f.Categories = list
	}
	if p.Category != "" {
		f.Categories = append(f.Categories, p.Category)
	}
	if len(p.Importance) > 0 {
		var n float64
		if json.Unmarshal(p.Importance, &n) == nil {
			f.Importance = n
		} else {
			var s string
			if json.Unmarshal(p.Importance, &s) == nil {
				var n2 float64
				if json.Unmarshal([]byte(s), &n2) == nil {
					f.Importance = n2
				}
			}
		}
	}
	return nil
}

func (e *extractedFacts) UnmarshalJSON(b []byte) error {
	var list []extractedFact
	if json.Unmarshal(b, &list) == nil {
		e.Facts = list
		return nil
	}
	var obj struct {
		Facts    []extractedFact `json:"facts"`
		Memories []extractedFact `json:"memories"`
	}
	if err := json.Unmarshal(b, &obj); err != nil {
		return err
	}
	if obj.Facts == nil && obj.Memories == nil {
		return errors.New("memory: extraction reply has no \"facts\" field")
	}
	e.Facts = append(obj.Facts, obj.Memories...)
	return nil
}

// decisions is the reply of the reconciliation prompt.
type decisions struct {
	Decisions []decision `json:"decisions"`
}

type decision struct {
	Fact   int
	Event  string
	ID     string
	Text   string
	Reason string
}

func (d *decision) UnmarshalJSON(b []byte) error {
	var p struct {
		Fact   json.RawMessage `json:"fact"`
		Event  string          `json:"event"`
		ID     json.RawMessage `json:"id"`
		Text   string          `json:"text"`
		Reason string          `json:"reason"`
	}
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	d.Fact = -1
	if len(p.Fact) > 0 {
		var n int
		if json.Unmarshal(p.Fact, &n) == nil {
			d.Fact = n
		} else {
			var s string
			if json.Unmarshal(p.Fact, &s) == nil {
				if json.Unmarshal([]byte(s), &n) == nil {
					d.Fact = n
				}
			}
		}
	}
	d.Event = strings.ToUpper(strings.TrimSpace(p.Event))
	switch d.Event {
	case "DELETE", "INVALIDATED", "CONTRADICT":
		d.Event = string(EventInvalidate)
	case "NONE", "SKIP", "NO_OP":
		d.Event = string(EventNoop)
	}
	if len(p.ID) > 0 && string(p.ID) != "null" {
		var s string
		if json.Unmarshal(p.ID, &s) == nil {
			d.ID = s
		} else {
			d.ID = strings.TrimSpace(string(p.ID))
		}
	}
	d.Text = strings.TrimSpace(p.Text)
	d.Reason = p.Reason
	return nil
}

func (d *decisions) UnmarshalJSON(b []byte) error {
	var list []decision
	if json.Unmarshal(b, &list) == nil {
		d.Decisions = list
		return nil
	}
	var obj struct {
		Decisions *[]decision `json:"decisions"`
		Memory    *[]decision `json:"memory"`
	}
	if err := json.Unmarshal(b, &obj); err != nil {
		return err
	}
	switch {
	case obj.Decisions != nil:
		d.Decisions = *obj.Decisions
	case obj.Memory != nil:
		d.Decisions = *obj.Memory
	default:
		return errors.New("memory: reconcile reply has no \"decisions\" field")
	}
	return nil
}
