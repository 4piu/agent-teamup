package settings

import "testing"

func TestDeliverySettingsDefaultsAndCrossBounds(t *testing.T) {
	s := Defaults()
	if s.FetchIntervalMS != 30000 || s.LandMessageCount != 10 || s.LandMessageBytes != 4096 || s.LandBatchBytes != 49152 {
		t.Fatalf("defaults: %+v", s)
	}
	for _, change := range []func(*Settings){
		func(s *Settings) { s.FetchIntervalMS = 999 }, func(s *Settings) { s.FetchIntervalMS = 600001 },
		func(s *Settings) { s.LandMessageCount = -1 }, func(s *Settings) { s.LandMessageCount = 101 },
		func(s *Settings) { s.LandMessageBytes = 511 }, func(s *Settings) { s.LandMessageBytes = s.MaxMessageBytes + 1 },
		func(s *Settings) { s.LandBatchBytes = s.LandMessageBytes - 1 }, func(s *Settings) { s.LandBatchBytes = 262145 },
	} {
		v := s
		change(&v)
		if v.Validate() == nil {
			t.Fatalf("accepted %+v", v)
		}
	}
	for _, l := range []int64{0, 100} {
		v := s
		v.LandMessageCount = l
		if err := v.Validate(); err != nil {
			t.Fatal(err)
		}
	}
	room, err := NewSnapshot(s)
	if err != nil {
		t.Fatal(err)
	}
	got, err := EffectiveFor(room, map[string]int64{"land_message_bytes": 512, "land_batch_bytes": 512, "land_message_count": 0, "fetch_interval_ms": 1000})
	if err != nil || got.Values.LandMessageCount != 0 || got.Values.LandBatchBytes != 512 {
		t.Fatalf("override: %+v %v", got, err)
	}
}
