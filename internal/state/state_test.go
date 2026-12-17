package state

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

// Two scheduled backups that start together each hold their own copy of the
// state. Whoever finishes last must not undo what the other one recorded.
func TestConcurrentStoresKeepEachOthersResults(t *testing.T) {
	t.Setenv("TINES_STATE_DIR", t.TempDir())
	const n = 8
	stores := make([]*Store, n)
	for i := range stores {
		s, err := Open()
		if err != nil {
			t.Fatal(err)
		}
		stores[i] = s
	}
	var wg sync.WaitGroup
	for i, s := range stores {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.Update(fmt.Sprint("stream", i), "target", func(_ *StreamState, ts *TargetState) { ts.LastOK = time.Now() })
			s.SetCapacity(fmt.Sprint("device", i), 100, 50)
		}()
	}
	wg.Wait()
	got, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	for i := range n {
		if ts, _ := got.Get(fmt.Sprint("stream", i), "target"); ts.LastOK.IsZero() {
			t.Errorf("result of stream%d was lost", i)
		}
		if !got.Device(fmt.Sprint("device", i)).KnownCapacity() {
			t.Errorf("capacity of device%d was lost", i)
		}
	}
}

func TestSizeHistoryKeepsTheLatestRuns(t *testing.T) {
	var ts TargetState
	start := time.Unix(1_700_000_000, 0)
	for i := range SizesKept + 5 {
		ts.RecordSize(start.Add(time.Duration(i)*24*time.Hour), int64(i))
	}
	if len(ts.Sizes) != SizesKept || ts.Sizes[0].Bytes != 5 || ts.Sizes[SizesKept-1].Bytes != SizesKept+4 {
		t.Errorf("kept %d, from %d to %d", len(ts.Sizes), ts.Sizes[0].Bytes, ts.Sizes[len(ts.Sizes)-1].Bytes)
	}
}
