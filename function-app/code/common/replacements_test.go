package common

import (
	"slices"
	"testing"

	"github.com/weka/go-cloud-lib/protocol"
)

func TestGetRefusedReplacements(t *testing.T) {
	instances := []protocol.HgInstance{
		{Id: "10", PrivateIp: "10.0.0.10"},
		{Id: "2", PrivateIp: "10.0.0.2"},
		{Id: "3", PrivateIp: "10.0.0.3"},
		{Id: "4", PrivateIp: ""}, // no NIC yet
	}

	tests := []struct {
		name   string
		failed []protocol.HgInstance
		want   []ReplacementInstance
	}{
		{name: "none refused", failed: nil, want: []ReplacementInstance{}},
		{
			// HgInstance.Id in the scale response is not the scale set instance id
			name:   "matched by ip, sorted numerically",
			failed: []protocol.HgInstance{{Id: "x", PrivateIp: "10.0.0.10"}, {Id: "y", PrivateIp: "10.0.0.2"}},
			want:   []ReplacementInstance{{InstanceId: "2", PrivateIp: "10.0.0.2"}, {InstanceId: "10", PrivateIp: "10.0.0.10"}},
		},
		{
			name:   "empty ip and instances gone from the scale set are ignored",
			failed: []protocol.HgInstance{{PrivateIp: ""}, {PrivateIp: "10.0.0.99"}},
			want:   []ReplacementInstance{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := GetRefusedReplacements(instances, tt.failed); !slices.Equal(got, tt.want) {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestReplacementsToAdd(t *testing.T) {
	three := Replacements{Refused: make([]ReplacementInstance, 3)}
	tests := []struct {
		name          string
		replacements  Replacements
		maxConcurrent int
		want          int
	}{
		{name: "disabled", replacements: three, maxConcurrent: 0, want: 0},
		{name: "capped", replacements: three, maxConcurrent: 1, want: 1},
		{name: "below cap", replacements: three, maxConcurrent: 5, want: 3},
		{name: "nothing refused", replacements: Replacements{}, maxConcurrent: 1, want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ReplacementsToAdd(tt.replacements, tt.maxConcurrent); got != tt.want {
				t.Errorf("got %d, want %d", got, tt.want)
			}
		})
	}
}

func TestMaxConcurrentReplacements(t *testing.T) {
	for env, want := range map[string]int{"": 0, "2": 2, "-1": 0, "abc": 0} {
		t.Setenv("MAX_CONCURRENT_REPLACEMENTS", env)
		if got := MaxConcurrentReplacements(); got != want {
			t.Errorf("MAX_CONCURRENT_REPLACEMENTS=%q: got %d, want %d", env, got, want)
		}
	}
}
