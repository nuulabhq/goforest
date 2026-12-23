package trace

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// FileRecorderOptions configures a FileRecorder.
type FileRecorderOptions struct {
	// Path of the active JSONL file (required). Rotated files are Path.1
	// (newest) … Path.N (oldest).
	Path string
	// MaxBytes rotates the active file once it grows past this size
	// (default 64 MiB).
	MaxBytes int64
	// MaxFiles is how many rotated files are kept besides the active one
	// (default 5).
	MaxFiles int
	// SkipRunning writes only finished spans. By default span starts are
	// written too, so a trace that is still running survives a restart.
	SkipRunning bool
	// FlushInterval is how often buffered lines are written to disk
	// (default 1s). Close and Flush write immediately.
	FlushInterval time.Duration
}

// FileRecorder is a Recorder that appends spans as JSON lines to a file with
// size-based rotation, so traces survive restarts. Rebuild a MemoryStore from
// its files with LoadFile. Writes go to an in-memory buffer that is flushed
// every FlushInterval, so recording never waits on the disk.
type FileRecorder struct {
	opts FileRecorderOptions

	mu     sync.Mutex
	f      *os.File
	w      *bufio.Writer
	size   int64
	err    error // first write error, reported by Flush / Close
	closed bool

	stop chan struct{}
	done chan struct{}
}

// NewFileRecorder opens (or creates) opts.Path for appending.
func NewFileRecorder(opts FileRecorderOptions) (*FileRecorder, error) {
	if opts.Path == "" {
		return nil, errors.New("trace: FileRecorder needs a path")
	}
	if opts.MaxBytes <= 0 {
		opts.MaxBytes = 64 << 20
	}
	if opts.MaxFiles <= 0 {
		opts.MaxFiles = 5
	}
	if opts.FlushInterval <= 0 {
		opts.FlushInterval = time.Second
	}
	if dir := filepath.Dir(opts.Path); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("trace: create trace dir: %w", err)
		}
	}
	fr := &FileRecorder{opts: opts, stop: make(chan struct{}), done: make(chan struct{})}
	if err := fr.open(); err != nil {
		return nil, err
	}
	go fr.flushLoop()
	return fr, nil
}

func (fr *FileRecorder) open() error {
	f, err := os.OpenFile(fr.opts.Path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("trace: open %s: %w", fr.opts.Path, err)
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	fr.f, fr.size = f, st.Size()
	fr.w = bufio.NewWriterSize(f, 64<<10)
	return nil
}

// OnStart implements Recorder.
func (fr *FileRecorder) OnStart(s SpanData) {
	if !fr.opts.SkipRunning {
		fr.write(s)
	}
}

// OnEnd implements Recorder.
func (fr *FileRecorder) OnEnd(s SpanData) { fr.write(s) }

func (fr *FileRecorder) write(s SpanData) {
	line, err := json.Marshal(s)
	if err != nil {
		return
	}
	line = append(line, '\n')
	fr.mu.Lock()
	defer fr.mu.Unlock()
	if fr.closed {
		return
	}
	if fr.size > 0 && fr.size+int64(len(line)) > fr.opts.MaxBytes {
		if err := fr.rotateLocked(); err != nil && fr.err == nil {
			fr.err = err
		}
	}
	if fr.w == nil {
		return
	}
	n, err := fr.w.Write(line)
	fr.size += int64(n)
	if err != nil && fr.err == nil {
		fr.err = err
	}
}

// rotateLocked shifts Path.(i) → Path.(i+1), Path → Path.1, and reopens Path.
func (fr *FileRecorder) rotateLocked() error {
	if fr.w != nil {
		_ = fr.w.Flush()
	}
	if fr.f != nil {
		_ = fr.f.Close()
	}
	fr.f, fr.w = nil, nil
	p := fr.opts.Path
	_ = os.Remove(fmt.Sprintf("%s.%d", p, fr.opts.MaxFiles))
	for i := fr.opts.MaxFiles - 1; i >= 1; i-- {
		_ = os.Rename(fmt.Sprintf("%s.%d", p, i), fmt.Sprintf("%s.%d", p, i+1))
	}
	if err := os.Rename(p, p+".1"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return fr.open()
}

func (fr *FileRecorder) flushLoop() {
	defer close(fr.done)
	t := time.NewTicker(fr.opts.FlushInterval)
	defer t.Stop()
	for {
		select {
		case <-fr.stop:
			return
		case <-t.C:
			_ = fr.Flush()
		}
	}
}

// Flush writes buffered spans to disk.
func (fr *FileRecorder) Flush() error {
	fr.mu.Lock()
	defer fr.mu.Unlock()
	if fr.w != nil {
		if err := fr.w.Flush(); err != nil && fr.err == nil {
			fr.err = err
		}
	}
	return fr.err
}

// Close flushes and closes the file. Spans recorded afterwards are dropped.
func (fr *FileRecorder) Close() error {
	fr.mu.Lock()
	if fr.closed {
		fr.mu.Unlock()
		return fr.err
	}
	fr.closed = true
	fr.mu.Unlock()
	close(fr.stop)
	<-fr.done

	fr.mu.Lock()
	defer fr.mu.Unlock()
	if fr.w != nil {
		if err := fr.w.Flush(); err != nil && fr.err == nil {
			fr.err = err
		}
	}
	if fr.f != nil {
		if err := fr.f.Close(); err != nil && fr.err == nil {
			fr.err = err
		}
	}
	fr.f, fr.w = nil, nil
	return fr.err
}

// LoadOptions configures LoadFile.
type LoadOptions struct {
	// MaxFiles is how many rotated files (Path.1 … Path.N) to read besides
	// Path (default 5, matching FileRecorderOptions).
	MaxFiles int
	// KeepRunning keeps spans that never ended as "running". By default they
	// are marked cancelled with error "interrupted: process restarted",
	// since the process that would have ended them is gone.
	KeepRunning bool
}

// LoadFile replays the JSONL files written by a FileRecorder at path (oldest
// rotation first) into store and returns the number of span records read.
// Missing files are skipped; malformed lines (a torn final write) are ignored.
func LoadFile(path string, store *MemoryStore, opts ...LoadOptions) (int, error) {
	var o LoadOptions
	if len(opts) > 0 {
		o = opts[0]
	}
	if o.MaxFiles <= 0 {
		o.MaxFiles = 5
	}
	files := make([]string, 0, o.MaxFiles+1)
	for i := o.MaxFiles; i >= 1; i-- {
		files = append(files, fmt.Sprintf("%s.%d", path, i))
	}
	files = append(files, path)

	// Keep the latest record per span, in first-seen order, before touching
	// the store, so eviction keeps the newest traces.
	type key struct{ trace, span string }
	latest := map[key]SpanData{}
	var order []key
	n := 0
	for _, name := range files {
		f, err := os.Open(name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return n, err
		}
		err = readLines(f, func(s SpanData) {
			n++
			k := key{s.TraceID, s.SpanID}
			prev, seen := latest[k]
			if !seen {
				order = append(order, k)
			} else if prev.Status != StatusRunning && s.Status == StatusRunning {
				return // never let a start record overwrite the end
			}
			latest[k] = s
		})
		f.Close()
		if err != nil {
			return n, fmt.Errorf("trace: read %s: %w", name, err)
		}
	}
	for _, k := range order {
		s := latest[k]
		if s.Status == StatusRunning && !o.KeepRunning {
			s.Status = StatusCancelled
			s.Error = "interrupted: process restarted"
			s.End = s.Start
			for _, ev := range s.Events {
				if ev.Time.After(s.End) {
					s.End = ev.Time
				}
			}
		}
		store.put(s)
	}
	return n, nil
}

// RestoreMemoryStore creates a MemoryStore holding up to maxTraces traces and
// loads the FileRecorder files at path into it.
func RestoreMemoryStore(path string, maxTraces int, opts ...LoadOptions) (*MemoryStore, error) {
	store := NewMemoryStore(maxTraces)
	_, err := LoadFile(path, store, opts...)
	return store, err
}

func readLines(r io.Reader, fn func(SpanData)) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var s SpanData
		if json.Unmarshal(line, &s) != nil || s.TraceID == "" || s.SpanID == "" {
			continue
		}
		fn(s)
	}
	return sc.Err()
}
