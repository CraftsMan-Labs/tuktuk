package policy

import "testing"

func TestEffectPolicy(t *testing.T) {
	for _, operation := range []string{"effect:dispatch", "effect:resolve", "effect:review", "effect:edit"} {
		if !Check(Operator, operation, "resource").Allowed {
			t.Errorf("operator denied %s", operation)
		}
		if Check("another-actor", operation, "resource").Allowed || Check(Operator, operation, "").Allowed {
			t.Errorf("%s granted without the local operator and a resource", operation)
		}
	}
	if Check(Operator, "effect:configure", "resource").Allowed {
		t.Error("operator unexpectedly granted an operation outside the allow list")
	}
}
