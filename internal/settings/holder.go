package settings

import "sync"

// Holder is the one synchronized place the running room reads its settings
// from. The configuration provider updates it on a reload or write; every
// reader takes a consistent copy with Get.
type Holder struct {
	mu    sync.RWMutex
	value Settings
}

// NewHolder validates the first value.
func NewHolder(initial Settings) (*Holder, error) {
	if err := initial.Validate(); err != nil {
		return nil, err
	}
	return &Holder{value: initial}, nil
}

// Get returns a copy of the current settings.
func (h *Holder) Get() Settings {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.value
}

// Set replaces the settings after validating them; an invalid value changes
// nothing.
func (h *Holder) Set(next Settings) error {
	if err := next.Validate(); err != nil {
		return err
	}
	h.mu.Lock()
	h.value = next
	h.mu.Unlock()
	return nil
}

// UpdateForTest changes the value without validation so a test can set a
// value the validator would refuse. Production code uses Set.
func (h *Holder) UpdateForTest(change func(*Settings)) {
	h.mu.Lock()
	change(&h.value)
	h.mu.Unlock()
}
