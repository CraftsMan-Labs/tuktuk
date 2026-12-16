package deployment

import "testing"

func TestCurrent(t *testing.T) {
	for setting, want := range map[string]Profile{
		"": Legacy, "connected": Connected, "restricted": Restricted, "air-gapped": AirGapped,
	} {
		t.Setenv("TUKTUK_PROFILE", setting)
		if got, err := Current(); err != nil || got != want {
			t.Errorf("Current with %q = %q, %v; want %q", setting, got, err, want)
		}
	}
	for _, setting := range []string{"legacy", "airgapped", "Restricted", " restricted", "\t"} {
		t.Setenv("TUKTUK_PROFILE", setting)
		if got, err := Current(); err == nil || got != "" {
			t.Errorf("Current accepted %q as %q: %v", setting, got, err)
		}
	}
}
