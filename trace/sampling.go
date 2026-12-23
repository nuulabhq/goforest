package trace

import (
	"crypto/sha256"
	"encoding/binary"
	"sync"
	"time"
)

// Sampled selects entire traces by stable hash. With KeepErrors or Slow set,
// it also buffers skipped traces until the root ends or a tail rule matches.
type Sampled struct {
	Next       Recorder
	Rate       float64
	KeepErrors bool
	Slow       time.Duration
	mu         sync.Mutex
	pending    map[string][]SpanData
}

func (s *Sampled) selected(id string) bool {
	sum := sha256.Sum256([]byte(id))
	return float64(binary.BigEndian.Uint32(sum[:]))/4294967296 < s.Rate
}
func (s *Sampled) OnStart(d SpanData) {
	if s.selected(d.TraceID) {
		s.Next.OnStart(d)
	}
}
func (s *Sampled) OnEnd(d SpanData) {
	if s.selected(d.TraceID) {
		s.Next.OnEnd(d)
		return
	}
	if !s.KeepErrors && s.Slow <= 0 {
		return
	}
	s.mu.Lock()
	if s.pending == nil {
		s.pending = make(map[string][]SpanData)
	}
	buf, exists := s.pending[d.TraceID]
	keep := exists && buf == nil || s.KeepErrors && d.Status == StatusError || s.Slow > 0 && d.End.Sub(d.Start) >= s.Slow
	if !exists && len(s.pending) >= 512 {
		for id := range s.pending {
			delete(s.pending, id)
			break
		}
	}
	if d.ParentID == "" {
		delete(s.pending, d.TraceID)
	} else if keep {
		s.pending[d.TraceID] = nil
	} else if len(buf) < 128 {
		s.pending[d.TraceID] = append(buf, d)
	}
	s.mu.Unlock()
	if keep {
		for _, span := range buf {
			s.Next.OnEnd(span)
		}
		s.Next.OnEnd(d)
	}
}
