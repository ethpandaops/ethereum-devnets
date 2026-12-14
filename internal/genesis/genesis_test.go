package genesis

import (
	"slices"
	"testing"
)

// Forks left out before the last scheduled fork activate with the fork
// before them; forks after it stay far in the future.
func TestForkEpochs(t *testing.T) {
	got, err := ForkEpochs(map[string]int{"deneb": 0, "electra": 5, "gloas": 10})
	if err != nil {
		t.Fatal(err)
	}
	// altair bellatrix capella deneb electra fulu gloas heze
	want := []string{"0", "0", "0", "0", "5", "5", "10", farFuture}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if _, err := ForkEpochs(map[string]int{"electra": 5, "fulu": 2}); err == nil {
		t.Error("fulu before electra: want an error")
	}
}
