// SPDX-FileCopyrightText: 2026 Dinko Korunic <dinko.korunic@gmail.com>
// SPDX-License-Identifier: MIT

package plan

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dkorunic/astro-recommender/internal/scoring"
)

// Best target per block in turn would take target 0 for block 0, but only
// target 0 can fill block 1 while target 1 nearly matches it in block 0.
func TestAssign(t *testing.T) {
	if got := assign([][]float64{{5, 4}, {4.9, 0}}, [][]float64{{60, 60}, {60, 0}}, 2); !slices.Equal(got, []int{1, 0}) {
		t.Errorf("assign = %v, want [1 0]", got)
	}
}

// A target is never placed in a block where it is not observable (score 0):
// X scores 5 in block 0 and 10 in block 1, Y 0 and 3.
func TestAssignNoZeroScore(t *testing.T) {
	if got := assign([][]float64{{5, 10}, {0, 3}}, [][]float64{{60, 60}, {0, 60}}, 2); !slices.Equal(got, []int{-1, 0}) {
		t.Errorf("assign = %v, want [-1 0]", got)
	}
}

// Three blocks whose best plan is a rotation of three targets, which no swap
// of two reaches from the best target per block in turn.
func TestAssignRotation(t *testing.T) {
	score := [][]float64{{10, 9, 0}, {0, 8, 7.5}, {9.5, 0, 6}}
	alt := [][]float64{{60, 60, 0}, {0, 60, 60}, {60, 0, 60}}
	if got := assign(score, alt, 3); !slices.Equal(got, []int{2, 0, 1}) {
		t.Errorf("assign = %v, want [2 0 1]", got)
	}
}

// A result without per-minute data (scored without perMinute) is a caller
// bug: Make says so instead of indexing out of range or planning nothing.
func TestMakeNoPerMinute(t *testing.T) {
	start := time.Date(2026, 10, 5, 20, 0, 0, 0, time.UTC)
	s := scoring.Sky{}
	for i := range 120 {
		s.Grid = append(s.Grid, start.Add(time.Duration(i)*time.Minute))
	}
	defer func() {
		if msg, _ := recover().(string); !strings.Contains(msg, "perMinute") {
			t.Errorf("Make without per-minute data: recover() = %q, want a perMinute panic", msg)
		}
	}()
	Make(&s, []scoring.Result{{Score: 1, Frame: 1}}, time.Hour)
}

// No observable targets must give empty blocks, not a panic.
func TestMakeNoResults(t *testing.T) {
	start := time.Date(2026, 10, 5, 20, 0, 0, 0, time.UTC)
	s := scoring.Sky{}
	for i := range 300 {
		s.Grid = append(s.Grid, start.Add(time.Duration(i)*time.Minute))
	}
	slots := Make(&s, nil, 2*time.Hour)
	if len(slots) != 3 {
		t.Fatalf("got %d slots, want 3", len(slots))
	}
	for _, sl := range slots {
		if sl.Result != nil {
			t.Errorf("slot %v has a target", sl.Start)
		}
	}
}
