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
