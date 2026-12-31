// SPDX-FileCopyrightText: 2026 Dinko Korunic <dinko.korunic@gmail.com>
// SPDX-License-Identifier: MIT

// Package plan splits the observing window into blocks and assigns one target
// to each.
package plan

import (
	"fmt"
	"math"
	"time"

	"github.com/dkorunic/astro-recommender/internal/scoring"
)

// Slot is one block of the night plan; Result is nil when nothing is observable.
type Slot struct {
	Start, End time.Time
	PeakAt     time.Time
	Result     *scoring.Result
	Score      float64
	PeakAlt    float64
}

// Make splits the window into blocks of length block, a remainder shorter
// than half of one joining the last, and assigns each
// block one target, together the plan with the highest total score (assign).
// Results must carry per-minute Alt and Weight over s.Grid (scoring.Score
// with perMinute); one without them is a caller bug and panics.
func Make(s *scoring.Sky, results []scoring.Result, block time.Duration) []Slot {
	// Below a minute the step would be 0 and the bounds loop endless.
	n := max(1, int(block/time.Minute))
	var bounds [][2]int
	for lo := 0; lo < len(s.Grid); lo += n {
		hi := min(lo+n, len(s.Grid))
		if b := len(bounds); b > 0 && 2*(hi-lo) < n { // minutes on a target of their own: not worth the slew
			bounds[b-1][1] = hi

			break
		}
		bounds = append(bounds, [2]int{lo, hi})
	}
	// score[j][b]: target j's summed weight over block b (x framing);
	// meanAlt[j][b]: its mean altitude there while observable.
	score := make([][]float64, len(results))
	meanAlt := make([][]float64, len(results))
	for j, r := range results {
		score[j] = make([]float64, len(bounds))
		meanAlt[j] = make([]float64, len(bounds))
		if len(r.Weight) != len(s.Grid) || len(r.Alt) != len(s.Grid) {
			panic(fmt.Sprintf("plan.Make: %s has no per-minute data for the grid; score with perMinute", r.Name))
		}
		for b, bd := range bounds {
			var sum, altSum float64
			var good int
			for i, w := range r.Weight[bd[0]:bd[1]] {
				if w > 0 {
					sum += w
					altSum += r.Alt[bd[0]+i]
					good++
				}
			}
			if good > 0 {
				score[j][b], meanAlt[j][b] = sum*r.Frame, altSum/float64(good)
			}
		}
	}

	pick := assign(score, meanAlt, len(bounds))

	plan := make([]Slot, len(bounds))
	for b, bd := range bounds {
		lo, hi := bd[0], bd[1]
		// A minute past the last sample, but never past the window's end,
		// which a -from/-to clip in a zone with an odd offset can put earlier.
		plan[b] = Slot{Start: s.Grid[lo], End: s.Grid[hi-1].Add(time.Minute)}
		if plan[b].End.After(s.End) {
			plan[b].End = s.End
		}
		if pick[b] < 0 {
			continue
		}
		p := &plan[b]
		p.Result = &results[pick[b]]
		p.Score = score[pick[b]][b] / float64(hi-lo)
		p.PeakAlt = -90
		for i := lo; i < hi; i++ {
			if a := p.Result.Alt[i]; a > p.PeakAlt {
				p.PeakAlt, p.PeakAt = a, s.Grid[i]
			}
		}
	}

	return plan
}

// altTie breaks ties on mean altitude in assign: far below any difference in
// score that matters, since a block sums up to a few hundred minutes' weights
// and altitudes stay under 90.
const altTie = 1e-9

// assign gives each block the target of the plan with the highest total
// score, each target at most once, never where it scores 0: the assignment
// problem, solved exactly by the Hungarian method (Kuhn-Munkres with
// potentials and shortest augmenting paths) in O(blocks² × targets). Higher
// mean altitude breaks ties. Returns the target index per block, -1 for none.
func assign(score, meanAlt [][]float64, blocks int) []int {
	// Columns 1..len(score) are the targets, the rest one empty choice per
	// block, which costs nothing; column 0 starts each augmenting path.
	cols := len(score) + blocks + 1
	cost := func(b, col int) float64 {
		if col > len(score) {
			return 0
		}

		return -score[col-1][b] - altTie*meanAlt[col-1][b]
	}
	u, v := make([]float64, blocks+1), make([]float64, cols) // potentials
	row := make([]int, cols)                                 // the block (from 1) holding each column, 0 for none
	way := make([]int, cols)                                 // the column before each on the path
	slack, seen := make([]float64, cols), make([]bool, cols)
	for b := 1; b <= blocks; b++ {
		for col := range slack {
			slack[col], seen[col] = math.Inf(1), false
		}
		row[0] = b
		at := 0
		for row[at] != 0 {
			seen[at] = true
			r, delta, next := row[at], math.Inf(1), 0
			for col := 1; col < cols; col++ {
				if seen[col] {
					continue
				}
				if c := cost(r-1, col) - u[r] - v[col]; c < slack[col] {
					slack[col], way[col] = c, at
				}
				if slack[col] < delta {
					delta, next = slack[col], col
				}
			}
			for col := range cols {
				if seen[col] {
					u[row[col]] += delta
					v[col] -= delta
				} else {
					slack[col] -= delta
				}
			}
			at = next
		}
		for ; at != 0; at = way[at] {
			row[at] = row[way[at]]
		}
	}
	pick := make([]int, blocks)
	for b := range pick {
		pick[b] = -1
	}
	for j := range score {
		if b := row[j+1] - 1; b >= 0 && score[j][b] > 0 {
			pick[b] = j
		}
	}

	return pick
}
