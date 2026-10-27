package settings

import (
	"sync"
	"testing"
)

func TestHolderRejectsInvalidAndStaysConsistentUnderRace(t *testing.T) {
	if _, err := NewHolder(Settings{}); err == nil {
		t.Fatal("invalid initial value accepted")
	}
	h, err := NewHolder(Defaults())
	if err != nil {
		t.Fatal(err)
	}
	bad := Defaults()
	bad.ExcerptBytes = 1
	if h.Set(bad) == nil || h.Get() != Defaults() {
		t.Fatal("invalid set changed the holder")
	}
	a, b := Defaults(), Defaults()
	a.ExcerptBytes, a.NormalDelayMS = 100, 100
	b.ExcerptBytes, b.NormalDelayMS = 200, 200
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < 500; j++ {
				h.Set(a)
				h.Set(b)
			}
		}()
		go func() {
			defer wg.Done()
			for j := 0; j < 500; j++ {
				if got := h.Get(); got.ExcerptBytes != got.NormalDelayMS && got != Defaults() {
					t.Errorf("torn read: %+v", got)
					return
				}
			}
		}()
	}
	wg.Wait()
}
