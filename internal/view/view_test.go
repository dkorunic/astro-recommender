// SPDX-FileCopyrightText: 2026 Dinko Korunic <dinko.korunic@gmail.com>
// SPDX-License-Identifier: MIT

package view

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dkorunic/astro-recommender/internal/astro"
	"github.com/dkorunic/astro-recommender/internal/catalog"
	"github.com/dkorunic/astro-recommender/internal/config"
	"github.com/dkorunic/astro-recommender/internal/plan"
	"github.com/dkorunic/astro-recommender/internal/scoring"
)

// The page hands Zone to Intl, which throws a RangeError on Go's "Local"
// and "Factory" (-tz Local, -tz Factory) and so stops the whole render.
func TestZone(t *testing.T) {
	factory, err := time.LoadLocation("Factory")
	if err != nil {
		t.Skip(err)
	}
	zagreb, err := time.LoadLocation("Europe/Zagreb")
	if err != nil {
		t.Skip(err)
	}
	for loc, want := range map[*time.Location]string{time.Local: "", factory: "UTC", zagreb: "Europe/Zagreb", time.UTC: "UTC"} {
		if got := zone(loc); got != want {
			t.Errorf("zone(%s) = %q, want %q", loc, got, want)
		}
	}
}

// The Moon's hours span dusk to dawn, as the bars do, not the window -from
// clips: on 20 October 2026 from Zagreb the first-quarter Moon is up at dusk
// and sets at 23:41 UTC, so a window from 00:30 holds none of it.
func TestMoonUpWholeNight(t *testing.T) {
	cfg := &config.Config{Lat: 45.8, Lon: 16, Loc: time.UTC, Extinction: 0.2, AltMin: 30, AltMax: 80}
	dusk, dawn, ok := astro.Window(time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC), cfg.Lat, cfg.Lon, astro.Astronomical)
	if !ok {
		t.Fatal("no night")
	}
	s := scoring.BuildSky(cfg, scoring.NoForecast(), time.Date(2026, 10, 21, 0, 30, 0, 0, time.UTC), dawn)
	s.Night = [2]time.Time{dusk, dawn}
	up := Build(cfg, &s, "", nil, nil).Night.MoonUp
	if len(up) != 1 || up[0][0] != dusk.Unix() || up[0][1] >= s.Start.Unix() || up[0][1] <= dusk.Unix() {
		t.Errorf("Moon up %v, want one span from dusk %v to before the window's %v", up, dusk, s.Start)
	}
}

// The page's and the terminal view's Moon limit carry the header's floors:
// through a narrowband filter the limit drops to its moonK.
func TestMoonFloor(t *testing.T) {
	cfg := &config.Config{Lat: 45.8, Lon: 16, Loc: time.UTC, Extinction: 0.2, AltMin: 30, AltMax: 80, Filter: "ha", FilterNM: 7}
	start := time.Date(2026, 10, 20, 18, 0, 0, 0, time.UTC)
	s := scoring.BuildSky(cfg, scoring.NoForecast(), start, start.Add(10*time.Hour))
	s.Night = [2]time.Time{s.Start, s.End}
	if n := Build(cfg, &s, "", nil, nil).Night; !strings.Contains(n.MoonLow, "through a filter") {
		t.Errorf("Moon limit %.0f° with floor %q, want a filter's", n.MoonSep, n.MoonLow)
	}
}

// moonUp samples every Step minutes and bisects the crossings: the spans of
// the minute-by-minute scan, over a month of nights at three latitudes.
func TestMoonUp(t *testing.T) {
	minutes := func(cfg *config.Config, dusk, dawn time.Time) [][2]int64 {
		spans := [][2]int64{}
		was := false
		for t := dusk; t.Before(dawn); t = t.Add(time.Minute) {
			ra, dec := astro.MoonTopo(t, cfg.Lat, cfg.Lon)
			up := astro.Altitude(ra, dec, t, cfg.Lat, cfg.Lon) > astro.MoonHorizon
			switch {
			case up && !was:
				spans = append(spans, [2]int64{t.Unix(), dawn.Unix()})
			case !up && was:
				spans[len(spans)-1][1] = t.Unix()
			}
			was = up
		}

		return spans
	}
	for _, lat := range []float64{45.8, -33.9, 78.2} {
		cfg := &config.Config{Lat: lat, Lon: 16}
		for d := range 30 {
			dusk := time.Date(2026, 11, 1+d, 17, 3, 20, 0, time.UTC)
			dawn := dusk.Add(13*time.Hour + 41*time.Minute + 30*time.Second)
			if got, want := moonUp(cfg, dusk, dawn), minutes(cfg, dusk, dawn); fmt.Sprint(got) != fmt.Sprint(want) {
				t.Errorf("lat %g, %s: %v, want %v", lat, dusk.Format(time.DateOnly), got, want)
			}
		}
	}
}

func TestMoonCurve(t *testing.T) {
	start := time.Date(2026, 1, 3, 18, 0, 0, 0, time.UTC)
	s := &scoring.Sky{Start: start, End: start.Add(11 * time.Minute)}
	for i := range 11 {
		s.Grid = append(s.Grid, start.Add(time.Duration(i)*time.Minute))
		s.MoonAlt = append(s.MoonAlt, float64(i)+0.04)
	}
	s.Night = [2]time.Time{start, s.End}
	doc := Build(&config.Config{Loc: time.UTC, Top: 1}, s, "", nil, nil)
	if want := []float64{0.1, 5, 10}; !slices.Equal(doc.Moon, want) {
		t.Errorf("Moon = %v, want %v", doc.Moon, want)
	}
	for alt, want := range map[float64]float64{-5: 0, astro.MoonHorizon: 0, -0.5: 0.1, 0: 0.1, 0.04: 0.1, 33.27: 33.3} {
		if got := moonAltitude(alt); got != want {
			t.Errorf("moonAltitude(%g) = %g, want %g", alt, got, want)
		}
	}
}

// A night with results: each listed one's curve, stretches, position and
// card agree with its Result, whether or not it was scored per minute, a
// comet's come from its track, and the plan points at the listed ranks.
func TestBuildResults(t *testing.T) {
	cfg := &config.Config{Lat: 45.8, Lon: 16, Loc: time.UTC, Extinction: 0.2, AltMin: 30, AltMax: 80, SizeMax: 300, Top: 3}
	start := time.Date(2026, 10, 14, 18, 0, 0, 0, time.UTC)
	s := scoring.BuildSky(cfg, scoring.NoForecast(), start, start.Add(9*time.Hour))
	s.Night = [2]time.Time{s.Start, s.End}
	// The comet crosses 3° of declination in the window, near the zenith.
	track := make([][2]float64, len(s.Grid))
	for i := range track {
		track[i] = [2]float64{20, 25 + 3*float64(i)/float64(len(track))}
	}
	results := scoring.Score(cfg, &s, []catalog.Target{
		{Name: "M 31", Type: "Galaxy", Description: "Andromeda", RADeg: 10.68, DecDeg: 41.27, Size: 178, Minor: 63, Mag: 3.4, SurfBr: 22.2},
		{Name: "N 1", Type: "Emission Nebula", RADeg: 40, DecDeg: 60, Size: 60, Minor: 60, Mag: -9999, BMag: 7},
		{Name: "C/1", Type: "Comet", Track: track, Mag: 9},
		{Name: "low", Type: "Galaxy", RADeg: 300, DecDeg: 5, Size: -9999, Mag: -9999},
	}, true)
	if len(results) != 4 {
		t.Fatalf("%d results, want 4", len(results))
	}
	slots := plan.Make(&s, results, 2*time.Hour+15*time.Minute)
	want := make([][]bool, len(results))
	for i := range results {
		want[i] = results[i].Obs
		if i%2 == 0 { // as without -plan: Build rescores these
			results[i].Obs = nil
		}
	}
	results[0].Mosaic = config.Mosaic{Cols: 2, Rows: 1}

	doc := Build(cfg, &s, "Somewhere", results, slots)
	if len(doc.Cards) != 3 || len(doc.Alt) != 3 || len(doc.Pos) != 3 || len(doc.Obs) != 3 || len(doc.Subs) != 3 || len(doc.Star) != 3 {
		t.Fatalf("%d cards, %d curves, %d positions, %d stretches; want the 3 of -n", len(doc.Cards), len(doc.Alt), len(doc.Pos), len(doc.Obs))
	}
	if n := doc.Night; n.Targets != 4 || n.Empty != "" || n.Place != "Somewhere" {
		t.Errorf("night %+v", n)
	}
	for i, c := range doc.Cards {
		r := results[i]
		if c.Name != r.Name || c.Score != r.Score || c.Foto != r.Foto || c.MaxAt != r.MaxAt.Unix() || c.Runs != r.Runs || c.RunFrom != r.RunFrom.Unix() || c.RunTo != r.RunTo.Unix() {
			t.Errorf("card %d %+v, result %s", i, c, r.Name)
		}
		if (c.Mosaic == "2x1") != (i == 0) || c.Comet != (r.Name == "C/1") || c.Emission != (r.Name == "N 1") {
			t.Errorf("%s: mosaic %q, comet %v, emission %v", c.Name, c.Mosaic, c.Comet, c.Emission)
		}
		// The curve peaks where the result does, and stands in the
		// observable stretches exactly when the minute was scored.
		if peak := slices.Max(doc.Alt[i]); math.Abs(peak-r.MaxAlt) > 0.3 {
			t.Errorf("%s: curve peaks at %.1f°, result at %.1f°", c.Name, peak, r.MaxAlt)
		}
		if len(doc.Obs[i]) != r.Runs {
			t.Errorf("%s: %d stretches, want %d", c.Name, len(doc.Obs[i]), r.Runs)
		}
		for k, at := range s.Grid {
			in := slices.ContainsFunc(doc.Obs[i], func(o [2]int64) bool { return at.Unix() >= o[0] && at.Unix() < o[1] })
			if in != want[i][k] {
				t.Fatalf("%s at %s: in a stretch %v, observable %v", c.Name, at.Format("15:04"), in, want[i][k])
			}
		}
	}
	card := func(name string) (Card, [3]float64) {
		i := slices.IndexFunc(doc.Cards, func(c Card) bool { return c.Name == name })
		if i < 0 {
			t.Fatalf("%s not listed", name)
		}

		return doc.Cards[i], doc.Pos[i]
	}
	if c, pos := card("M 31"); c.Size != 178 || c.Minor != 63 || c.Mag != 3.4 || c.SB != 22.2 || c.SBGuess || pos != [3]float64{10.68, 41.27, 178} {
		t.Errorf("M 31 %+v at %v", c, pos)
	}
	if c, _ := card("N 1"); c.Minor != 0 || c.Mag != 0 || c.BMag != 7 || !c.SBGuess {
		t.Errorf("N 1 %+v: want B 7, no minor axis of a disc and a derived surface brightness", c)
	}
	// Culminating south of a 45.8° zenith, a little past the meridian as its
	// declination rises: from the track, not the catalog position (0, 0).
	if c, pos := card("C/1"); math.Abs(c.MaxAz-180) > 5 || c.Size != 0 || math.Abs(pos[1]-26.5) > 0.3 {
		t.Errorf("comet %+v at %v", c, pos)
	}
	if len(doc.Plan) != len(slots) {
		t.Fatalf("%d plan slots, want %d", len(doc.Plan), len(slots))
	}
	unlisted := false
	for i, sl := range doc.Plan {
		if r := slots[i].Result; r == nil || sl.Name != r.Name || sl.Score != slots[i].Score || sl.From != slots[i].Start.Unix() || sl.To != slots[i].End.Unix() {
			t.Errorf("slot %d: %+v", i, sl)
		}
		switch {
		case sl.Name == results[3].Name:
			unlisted = sl.Rank == 0
		case sl.Rank < 1 || sl.Rank > 3 || results[sl.Rank-1].Name != sl.Name:
			t.Errorf("slot %d: %s at rank %d", i, sl.Name, sl.Rank)
		}
	}
	if !unlisted {
		t.Errorf("plan %+v: want %s, beyond -n, without a rank", doc.Plan, results[3].Name)
	}
}
