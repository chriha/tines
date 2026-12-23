// Package state persists run history (separate from config so the config
// stays a clean, portable description of intent).
package state

import (
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

type TargetState struct {
	LastRun     time.Time `json:"last_run,omitempty"`
	LastOK      time.Time `json:"last_ok,omitempty"`
	LastStatus  string    `json:"last_status,omitempty"` // ok | failed | cancelled
	LastMessage string    `json:"last_message,omitempty"`
	LastVerify  time.Time `json:"last_verify,omitempty"`
	VerifyOK    bool      `json:"verify_ok,omitempty"`
	CheckedAt   time.Time `json:"checked_at,omitempty"`
	Behind      int       `json:"behind"` // files a sync would touch; -1 unknown
	BehindBytes int64     `json:"behind_bytes,omitempty"`
	Sizes       []Size    `json:"sizes,omitempty"` // after each successful run, oldest first
}

// Size is how much a backup held after one run.
type Size struct {
	At    time.Time `json:"at"`
	Bytes int64     `json:"bytes"`
}

// SizesKept is how many runs back the size history goes: two months of daily backups.
const SizesKept = 60

// RecordSize adds the size after a run, forgetting the oldest beyond SizesKept.
func (ts *TargetState) RecordSize(at time.Time, bytes int64) {
	ts.Sizes = append(ts.Sizes, Size{at, bytes})
	if extra := len(ts.Sizes) - SizesKept; extra > 0 {
		ts.Sizes = append([]Size(nil), ts.Sizes[extra:]...)
	}
}

// DeviceState is what we last learned about a registered target itself,
// independent of any stream. It stays available while the drive is unplugged.
type DeviceState struct {
	Total      int64     `json:"total,omitempty"`
	Free       int64     `json:"free,omitempty"`
	CapacityAt time.Time `json:"capacity_at,omitempty"`
	LastSeen   time.Time `json:"last_seen,omitempty"`
}

// KnownCapacity reports whether a capacity reading was ever stored.
func (d DeviceState) KnownCapacity() bool { return !d.CapacityAt.IsZero() && d.Total > 0 }

type StreamState struct {
	LastSourceFiles int64                   `json:"last_source_files,omitempty"`
	Targets         map[string]*TargetState `json:"targets"`
}

type Store struct {
	mu   sync.Mutex
	path string
	Data struct {
		Streams map[string]*StreamState `json:"streams"`
		Devices map[string]*DeviceState `json:"devices,omitempty"`
	}
}

func Dir() string {
	if d := os.Getenv("TINES_STATE_DIR"); d != "" {
		return d
	}
	if x := os.Getenv("XDG_STATE_HOME"); x != "" {
		return filepath.Join(x, "tines")
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".local", "state", "tines")
}

func Open() (*Store, error) {
	s := &Store{path: filepath.Join(Dir(), "state.json")}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

// load replaces the in-memory state with what is on disk.
func (s *Store) load() error {
	b, err := os.ReadFile(s.path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	data := s.Data
	data.Streams, data.Devices = nil, nil
	if err == nil {
		_ = json.Unmarshal(b, &data) // corrupt state is not fatal; it is only a cache
	}
	if data.Streams == nil {
		data.Streams = map[string]*StreamState{}
	}
	if data.Devices == nil {
		data.Devices = map[string]*DeviceState{}
	}
	s.Data = data
	return nil
}

// change applies fn to the state on disk and saves it. Other tines processes
// write the same file, so it is re-read under a lock: saving our older copy
// would undo what they recorded in the meantime. If locking or re-reading
// fails, fn only changes the copy in memory and the file is left alone.
func (s *Store) change(fn func()) {
	unlock, err := LockFile(s.path)
	if err == nil {
		defer unlock()
		err = s.load()
	}
	fn()
	if err != nil {
		log.Printf("tines: state not saved: %v", err)
		return
	}
	_ = s.save()
}

// LockFile takes an exclusive lock for rewriting the file at path, waiting for
// other processes to release it. The lock is held on <path>.lock, because path
// itself is replaced on every write.
func LockFile(path string) (unlock func(), err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
		if err != syscall.EINTR {
			break
		}
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil
}

// Update mutates the target state under lock and saves.
func (s *Store) Update(streamID, targetID string, fn func(*StreamState, *TargetState)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.change(func() {
		ss := s.stream(streamID)
		ts := ss.Targets[targetID]
		if ts == nil {
			ts = &TargetState{Behind: -1}
			ss.Targets[targetID] = ts
		}
		fn(ss, ts)
	})
}

func (s *Store) stream(id string) *StreamState {
	ss := s.Data.Streams[id]
	if ss == nil {
		ss = &StreamState{Targets: map[string]*TargetState{}}
		s.Data.Streams[id] = ss
	}
	if ss.Targets == nil {
		ss.Targets = map[string]*TargetState{}
	}
	return ss
}

// Get returns a copy of the target state (Behind=-1 when unknown).
func (s *Store) Get(streamID, targetID string) (TargetState, StreamState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ss := s.stream(streamID)
	if ts := ss.Targets[targetID]; ts != nil {
		return *ts, StreamState{LastSourceFiles: ss.LastSourceFiles}
	}
	return TargetState{Behind: -1}, StreamState{LastSourceFiles: ss.LastSourceFiles}
}

// Device returns the last known state of a registered target.
func (s *Store) Device(id string) DeviceState {
	s.mu.Lock()
	defer s.mu.Unlock()
	if d := s.Data.Devices[id]; d != nil {
		return *d
	}
	return DeviceState{}
}

// UpdateDevice mutates a target's device state under lock and saves.
func (s *Store) UpdateDevice(id string, fn func(*DeviceState)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.change(func() {
		d := s.Data.Devices[id]
		if d == nil {
			d = &DeviceState{}
			s.Data.Devices[id] = d
		}
		fn(d)
	})
}

// SeenConnected records that the target answered just now.
func (s *Store) SeenConnected(id string) {
	s.UpdateDevice(id, func(d *DeviceState) { d.LastSeen = time.Now() })
}

// SetCapacity stores a fresh capacity reading.
func (s *Store) SetCapacity(id string, total, free int64) {
	s.UpdateDevice(id, func(d *DeviceState) {
		d.Total, d.Free, d.CapacityAt, d.LastSeen = total, free, time.Now(), time.Now()
	})
}

func (s *Store) save() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(s.Data, "", "  ")
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// ---- per-stream run lock ---------------------------------------------

type Lock struct{ f *os.File }

var ErrLocked = errors.New("stream is already running (in this or another tines process)")

func LockStream(id string) (*Lock, error) {
	dir := filepath.Join(Dir(), "locks")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, id+".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, ErrLocked
	}
	return &Lock{f}, nil
}

func (l *Lock) Unlock() {
	_ = syscall.Flock(int(l.f.Fd()), syscall.LOCK_UN)
	l.f.Close()
}
