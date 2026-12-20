package plan

import (
	"fmt"
	"strings"
	"testing"
)

func TestGraphLimits(t *testing.T) {
	var steps []string
	for i := 0; i < 64; i++ {
		steps = append(steps, fmt.Sprintf(`{"id":"s%d","type":"approval","prompt":"Continue?","onApprove":"s%d"}`, i, i+1))
		if i < 62 {
			continue
		}
		text := fmt.Sprintf(`{"version":1,"id":"chain","start":"s0","steps":[%s,{"id":"s%d","type":"end"}]}`, strings.Join(steps, ","), i+1)
		_, err := Parse([]byte(text + strings.Repeat(" ", MaxPlan-len(text))))
		if (err == nil) != (i == 62) {
			t.Fatalf("%d steps at limit: %v", i+2, err)
		}
	}
}

func TestAttemptLimit(t *testing.T) {
	for _, value := range []string{"null", "0", "-1", "1.5", `"1"`, "513", "1", "512"} {
		p, err := Parse([]byte(`{"version":1,"id":"p","start":"done","steps":[{"id":"done","type":"end"}],"maxModelAttempts":` + value + `}`))
		if value == "1" || value == "512" {
			if err != nil || fmt.Sprint(p.MaxModelAttempts) != value {
				t.Fatalf("limit %s not preserved: %v", value, err)
			}
		} else if err == nil {
			t.Fatalf("accepted invalid ceiling %s", value)
		}
	}
}

func TestOptionalRunLimits(t *testing.T) {
	const base = `{"version":1,"id":"p","start":"done","steps":[{"id":"done","type":"end"}]`
	p, err := Parse([]byte(base + `}`))
	if err != nil || p.MaxOutputTokens != 0 || p.MaxExecutionSeconds != 0 {
		t.Fatalf("omitted limits: %+v, %v", p, err)
	}

	configured := fmt.Sprintf(`%s,"maxOutputTokens":1,"maxExecutionSeconds":%d}`, base, maxExecutionSeconds)
	p, err = Parse([]byte(configured))
	if err != nil || p.MaxOutputTokens != 1 || int64(p.MaxExecutionSeconds) != maxExecutionSeconds {
		t.Fatalf("configured limits: %+v, %v", p, err)
	}

	for _, field := range []string{"maxOutputTokens", "maxExecutionSeconds"} {
		for _, value := range []string{"null", "0", "-1", "1.5", `"1"`, "true", "1e40", "9223372036854775808"} {
			if _, err := Parse([]byte(fmt.Sprintf(`%s,%q:%s}`, base, field, value))); err == nil {
				t.Errorf("accepted invalid %s=%s", field, value)
			}
		}
	}
	if _, err := Parse([]byte(fmt.Sprintf(`%s,"maxExecutionSeconds":%d}`, base, maxExecutionSeconds+1))); err == nil {
		t.Fatal("accepted seconds that overflow time.Duration")
	}
}
