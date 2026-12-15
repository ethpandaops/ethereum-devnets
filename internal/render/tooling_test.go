package render

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/ethpandaops/ethereum-devnets/internal/spec"
)

// upgradoor reads inclusive ranges and rejects overlaps, so half-open ranges
// must lose one at the end, and a duplicated range must appear only once.
func TestValidatorRanges(t *testing.T) {
	hosts := []Host{
		{Name: "b", Validators: []spec.Range{{Start: 100, End: 200}, {Start: 300, End: 310}}},
		{Name: "a", Validators: []spec.Range{{Start: 0, End: 100}}},
		// Overlaps b on 150-199 and holds 200-249 alone.
		{Name: "c", Validators: []spec.Range{{Start: 150, End: 250}}},
		// Entirely inside b's 100-200.
		{Name: "d", Validators: []spec.Range{{Start: 120, End: 130}}},
		{Name: "bootnode-1"},
	}
	raw, err := ValidatorRanges(hosts)
	if err != nil {
		t.Fatal(err)
	}
	var got struct{ Ranges map[string]string }
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"0-99": "a", "100-199": "b", "200-249": "c", "300-309": "b"}
	if !reflect.DeepEqual(got.Ranges, want) {
		t.Fatalf("got %v, want %v", got.Ranges, want)
	}
}
