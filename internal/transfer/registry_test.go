package transfer

import (
	"errors"
	"sync"
	"testing"
	"time"
)

func TestTrackerStopIdempotent(t *testing.T) {
	var n int
	r := NewRegistry(func(ProgressData) { n++ })
	tr, err := r.New("sess", TypeUpload, "local", "remote", 100)
	if err != nil {
		t.Fatal(err)
	}
	tr.Stop(nil)
	tr.Stop(nil)
	if n < 2 {
		t.Fatalf("expected at least create+done events, got %d", n)
	}
}

func TestNewWithRejectsDuplicateActiveID(t *testing.T) {
	r := NewRegistry(nil)
	tr, err := r.NewWith("sess", TypeUpload, "a", "b", 10, NewOpts{ID: "same"})
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Stop(nil)
	if _, err := r.NewWith("sess", TypeUpload, "c", "d", 10, NewOpts{ID: "same"}); err == nil {
		t.Fatal("expected duplicate active id error")
	}
	if !r.HasActive("same") {
		t.Fatal("expected HasActive")
	}
}

func TestTrackerStopRecordsErrorAndWait(t *testing.T) {
	r := NewRegistry(nil)
	tr, err := r.New("sess", TypeDownload, "local", "remote", 10)
	if err != nil {
		t.Fatal(err)
	}
	want := errors.New("download failed")
	tr.Stop(want)
	if got := tr.Wait(); got == nil || got.Error() != want.Error() {
		t.Fatalf("Wait()=%v, want %v", got, want)
	}
}

// Rate feeds the queue row's "<n>/s" label, so it has to be a throughput
// in bytes per second, not a percentage of the total.
func TestTrackerRateIsBytesPerSecond(t *testing.T) {
	var mu sync.Mutex
	var last ProgressData
	r := NewRegistry(func(p ProgressData) {
		mu.Lock()
		last = p
		mu.Unlock()
	})
	// 2000 of 100000 bytes is 2%: a percent-based rate stays below 100.
	tr, err := r.New("sess", TypeUpload, "a", "b", 100000)
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Stop(nil)
	tr.AddTransferred(2000)

	deadline := time.Now().Add(4 * time.Second)
	for {
		mu.Lock()
		rate := last.Rate
		mu.Unlock()
		if rate > 500 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("Rate = %v, want a bytes-per-second figure > 500", rate)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
