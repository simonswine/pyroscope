package querysession

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	querysessionv1 "github.com/grafana/pyroscope/api/gen/proto/go/querysession/v1"
)

func TestPriorityHint(t *testing.T) {
	for _, tc := range []struct {
		op         string
		hint       querysessionv1.PriorityHint
		background bool
	}{
		{"query", 0, true},
		{"next", 0, false},
		{"query", querysessionv1.PriorityHint_PRIORITY_HINT_INTERACTIVE, false},
		{"next", querysessionv1.PriorityHint_PRIORITY_HINT_BACKGROUND, true},
	} {
		b, err := json.Marshal(Request{ID: "q", Op: tc.op, Type: "LabelNames", PriorityHint: tc.hint})
		require.NoError(t, err)
		if tc.hint == 0 {
			require.NotContains(t, string(b), "priority_hint")
		} else {
			require.Contains(t, string(b), `"priority_hint"`)
			require.Contains(t, string(b), tc.hint.String())
		}
		var decoded Request
		require.NoError(t, json.Unmarshal(b, &decoded))
		require.Equal(t, tc.hint, decoded.PriorityHint)
		require.Equal(t, tc.background, decoded.background())
	}
	var decoded Request
	require.ErrorContains(t, json.Unmarshal([]byte(`{"id":"q","next":{},"priority_hint":99}`), &decoded), "unsupported priority hint")
}
