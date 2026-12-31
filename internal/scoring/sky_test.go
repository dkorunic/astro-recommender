// SPDX-FileCopyrightText: 2026 Dinko Korunic <dinko.korunic@gmail.com>
// SPDX-License-Identifier: MIT

package scoring

import (
	"context"
	"errors"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/dkorunic/astro-recommender/internal/atmos"
	"github.com/dkorunic/astro-recommender/internal/config"
	"github.com/dkorunic/astro-recommender/internal/weather"
)

func TestRamp(t *testing.T) {
	// ramp: higher-is-worse (transparency) and higher-is-better (dew spread).
	for _, c := range [][5]float64{
		{1, 1, 8, 0.5, 1},
		{8, 1, 8, 0.5, 0.5},
		{4.5, 1, 8, 0.5, 0.75},
		{9, 1, 8, 0.5, 0.5},
		{5, 4, 1, 0.7, 1},
		{2.5, 4, 1, 0.7, 0.85},
		{0, 4, 1, 0.7, 0.7},
	} {
		if got := ramp(c[0], c[1], c[2], c[3]); math.Abs(got-c[4]) > 1e-9 {
			t.Errorf("ramp%v = %v", c[:4], got)
		}
	}
}

func TestExtinctionAt(t *testing.T) {
	s := Sky{Elevation: math.NaN()}
	if k := s.ExtinctionAt(time.Now(), 0.2); k != 0.2 {
		t.Errorf("extinctionAt without elevation = %v, want fallback 0.2", k)
	}
	s.Elevation = 0
	if k := s.ExtinctionAt(time.Now(), 0.2); math.Abs(k-atmos.ExtinctionCoeff(0, atmos.TypicalAOD)) > 1e-12 {
		t.Errorf("extinctionAt without AOD = %v, want typical", k)
	}
}

// Minutes the forecast does not cover get the covered minutes' mean quality,
// not a clear sky; no forecast at all is clear.
func TestBuildSkyPartialForecast(t *testing.T) {
	cfg := &config.Config{Lat: 45.8, Lon: 16, Extinction: 0.2}
	start := time.Date(2026, 10, 5, 20, 0, 0, 0, time.UTC)
	end := start.Add(3 * time.Hour)
	f := NoForecast()
	if s := BuildSky(cfg, f, start, end); s.Quality[0] != 1 || s.Quality[len(s.Grid)-1] != 1 {
		t.Errorf("no forecast: quality %v..%v, want 1", s.Quality[0], s.Quality[len(s.Grid)-1])
	}
	// 20:00 overcast, 21:00 clear (dew spread and wind harmless), 22:00 missing.
	clear := weather.HourWeather{Temp: 10, DewPoint: 0}
	f.Weather = map[int64]weather.HourWeather{
		start.Unix():                {Cloud: 100, Temp: 10, DewPoint: 0},
		start.Add(time.Hour).Unix(): clear,
	}
	// Cloud is the nearest hour's: 20:30-20:59 is 21:00's clear sky, 21:30-21:59
	// too (22:00 missing), so the covered minutes' mean is 90/120.
	s := BuildSky(cfg, f, start, end)
	for i, want := range map[int]float64{0: 0, 29: 0, 30: 1, 60: 1, 120: 0.75, 179: 0.75} {
		if got := s.Quality[i]; math.Abs(got-want) > 1e-9 {
			t.Errorf("minute %d: quality %v, want %v", i, got, want)
		}
	}
	// Rain is a gate: 0.1 mm in the hour zeroes it whatever the cloud cover,
	// a trace halves it, and an unknown amount (NaN) does nothing.
	wet := clear
	wet.Precip = 0.1
	trace := clear
	trace.Precip = 0.05
	unknown := clear
	unknown.Precip = math.NaN()
	f.Weather = map[int64]weather.HourWeather{start.Unix(): wet, start.Add(time.Hour).Unix(): trace, start.Add(2 * time.Hour).Unix(): unknown}
	s = BuildSky(cfg, f, start, end)
	for i, want := range map[int]float64{0: 0, 60: 0.5, 120: 1} {
		if got := s.Quality[i]; math.Abs(got-want) > 1e-9 {
			t.Errorf("rain minute %d: quality %v, want %v", i, got, want)
		}
	}
	// Transparency only up to 22:30 (the 21:00 point; 7Timer ends sooner than
	// Open-Meteo): its worst class halves quality, and the uncovered rest
	// (minute 179) gets the same mean factor (0.5), not a perfect 1.
	f.Weather = nil
	f.Astro = map[int64]weather.AstroBlock{start.Add(time.Hour).Unix(): {Seeing: 1, Transparency: 8}}
	s = BuildSky(cfg, f, start, end)
	for i, want := range map[int]float64{0: 0.5, 60: 0.5, 179: 0.5} {
		if got := s.Quality[i]; math.Abs(got-want) > 1e-9 {
			t.Errorf("transparency minute %d: quality %v, want %v", i, got, want)
		}
	}
}

// TestFillGapsWarns: a fetched forecast that misses the whole window (7Timer
// with a far -date) must warn, not silently assume a perfect sky; nothing
// fetched stays silent.
func TestFillGapsWarns(t *testing.T) {
	stderr := func(fetched bool) string {
		t.Helper()
		f, err := os.CreateTemp(t.TempDir(), "stderr")
		if err != nil {
			t.Fatal(err)
		}
		old := os.Stderr
		os.Stderr = f
		v := make([]float64, 3)
		fillGaps("transparency", v, make([]bool, 3), fetched, 3*time.Minute)
		os.Stderr = old
		out, err := os.ReadFile(f.Name())
		if err != nil {
			t.Fatal(err)
		}
		if v[0] != 1 {
			t.Errorf("fetched %v: uncovered quality %v, want 1", fetched, v[0])
		}

		return string(out)
	}
	if out := stderr(true); !strings.Contains(out, "does not cover") {
		t.Errorf("fetched but uncovered: stderr %q, want a warning", out)
	}
	if out := stderr(false); out != "" {
		t.Errorf("nothing fetched: stderr %q, want none", out)
	}
}

// missingSeeing counts the fallback hours (weather, no 7Timer point) and
// those among them without an estimate; a partial profile shows up too.
func TestMissingSeeing(t *testing.T) {
	start := time.Date(2026, 10, 9, 18, 0, 0, 0, time.UTC)
	end := start.Add(2 * time.Hour)
	h0, h1 := start.Unix(), start.Add(time.Hour).Unix()
	profile := weather.HourWeather{Seeing: 1.2}
	astro := map[int64]weather.AstroBlock{weather.AstroKey(start): {}, weather.AstroKey(start.Add(time.Hour)): {}}
	for name, c := range map[string]struct {
		f               Forecast
		missing, needed int
	}{
		"no weather":                {Forecast{}, 0, 0},
		"no levels":                 {Forecast{Weather: map[int64]weather.HourWeather{h0: {}, h1: {}}}, 2, 2},
		"7Timer covers all":         {Forecast{Weather: map[int64]weather.HourWeather{h0: {}, h1: {}}, Astro: astro}, 0, 0},
		"one hour with an estimate": {Forecast{Weather: map[int64]weather.HourWeather{h0: {}, h1: profile}}, 1, 2},
		"both with an estimate":     {Forecast{Weather: map[int64]weather.HourWeather{h0: profile, h1: profile}}, 0, 2},
	} {
		if missing, needed := missingSeeing(c.f, start, end); missing != c.missing || needed != c.needed {
			t.Errorf("%s: missingSeeing = %d of %d, want %d of %d", name, missing, needed, c.missing, c.needed)
		}
	}
}

// seeingWarning speaks only when some hour needs the estimate: then the
// fetch error if the profile failed, else the count of hours without one.
func TestSeeingWarning(t *testing.T) {
	start := time.Date(2026, 10, 9, 18, 0, 0, 0, time.UTC)
	end := start.Add(2 * time.Hour)
	h0, h1 := start.Unix(), start.Add(time.Hour).Unix()
	astro := map[int64]weather.AstroBlock{weather.AstroKey(start): {}, weather.AstroKey(start.Add(time.Hour)): {}}
	failed := errors.New("open-meteo: HTTP status 500")
	for name, c := range map[string]struct {
		f    Forecast
		err  error
		want string
	}{
		"7Timer covers all, profile failed": {Forecast{Weather: map[int64]weather.HourWeather{h0: {}, h1: {}}, Astro: astro}, failed, ""},
		"needed, profile failed":            {Forecast{Weather: map[int64]weather.HourWeather{h0: {}, h1: {}}}, failed, "no upper-air profile, no seeing estimate: open-meteo: HTTP status 500"},
		"needed, one missing":               {Forecast{Weather: map[int64]weather.HourWeather{h0: {}, h1: {Seeing: 1.2}}}, nil, "no usable upper-air seeing estimate for 1 of the 2 hours without a 7Timer point"},
		"needed, none missing":              {Forecast{Weather: map[int64]weather.HourWeather{h0: {Seeing: 1.1}, h1: {Seeing: 1.2}}}, nil, ""},
		"no weather at all":                 {Forecast{}, failed, ""},
	} {
		if got := seeingWarning(c.f, c.err, start, end); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// mergeProfile computes the estimate for the hours the surface forecast
// has; hours only the profile has are not weather.
func TestMergeProfile(t *testing.T) {
	w := map[int64]weather.HourWeather{0: {Cloud: 10}, 3600: {Cloud: 20}}
	lv := []weather.Level{{P: 998, Z: 122, T: 12, Wind: 5, Dir: 270}, {P: 850, Z: 1500, T: 10, Dir: 270}, {P: 500, Z: 5500, T: -20, Wind: 20, Dir: 270}, {P: 250, Z: 10500, T: -50, Wind: 30, Dir: 270}}
	mergeProfile(w, map[int64][]weather.Level{3600: lv, 7200: lv})
	if len(w) != 2 || w[0].Seeing != 0 || w[3600].Seeing != weather.Seeing(lv) || w[3600].Seeing == 0 || w[3600].Cloud != 20 {
		t.Errorf("merged %+v", w)
	}
	mergeProfile(w, nil)
	if w[3600].Seeing == 0 {
		t.Error("a nil profile cleared the estimate")
	}
}

// -no-weather fetches nothing: a context already cancelled makes any fetch
// that slips through fail at once with a stderr warning, and no network.
// The fetches themselves need the network and are not tested here.
func TestFetchForecastNoWeather(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	start := time.Date(2026, 10, 5, 20, 0, 0, 0, time.UTC)
	old := os.Stderr
	os.Stderr = f
	got := FetchForecast(ctx, &config.Config{Lat: 45.8, Lon: 16, NoWeather: true}, start, start.Add(time.Hour), Site{})
	os.Stderr = old
	out, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	if got.Weather != nil || got.Astro != nil || got.AOD != nil || !math.IsNaN(got.Elevation) || len(out) != 0 {
		t.Errorf("-no-weather: %+v, stderr %q", got, out)
	}
}

// The blur's seeing is the upper-air estimate, which matches DIMMs better
// than 7Timer's class does; the class stands in for hours without one, then
// typicalSeeing.
func TestSkySeeingOrder(t *testing.T) {
	start := time.Date(2026, 10, 9, 18, 0, 0, 0, time.UTC)
	h0 := start.Unix()
	astro := map[int64]weather.AstroBlock{weather.AstroKey(start): {Seeing: 6}}
	for name, c := range map[string]struct {
		f    Forecast
		want float64
	}{
		"estimate over 7Timer": {Forecast{Weather: map[int64]weather.HourWeather{h0: {Seeing: 0.8}}, Astro: astro}, 0.8},
		"7Timer without one":   {Forecast{Weather: map[int64]weather.HourWeather{h0: {}}, Astro: astro}, weather.SeeingArcsec(6)},
		"neither":              {Forecast{Weather: map[int64]weather.HourWeather{h0: {}}}, typicalSeeing},
	} {
		if s := BuildSky(mutCfg(), c.f, start, start.Add(time.Hour)); s.Seeing[0] != c.want {
			t.Errorf("%s: seeing %v, want %v", name, s.Seeing[0], c.want)
		}
	}
}

// A forecast gust counts up to maxGustFactor times the mean wind: a
// mountain grid point's 40 km/h gusts in a 5 km/h breeze are the model's.
func TestGustCap(t *testing.T) {
	for _, c := range [][3]float64{{40, 5, 20}, {40, 10, 30}, {30, 15, 30}, {0, 10, 0}, {25, 0, 20}, {3, 0, 3}} {
		if got := Gust(c[0], c[1]); got != c[2] {
			t.Errorf("Gust(%v, %v) = %v, want %v", c[0], c[1], got, c[2])
		}
	}
}

// The models' clouds merge by hour, NaN where one has none, and disagree
// from weather.Disagree points on; an unknown one never does.
func TestModelsDisagree(t *testing.T) {
	m := mergeModels([]map[int64]float64{{0: 100, 3600: 50}, {3600: 10}})
	if len(m) != 2 || !math.IsNaN(m[0][1]) || m[3600] != (ModelCloud{50, 10}) {
		t.Fatalf("merged %v", m)
	}
	if !m[0].disagrees(100-weather.Disagree) || m[0].disagrees(100-weather.Disagree+1) {
		t.Error("threshold")
	}
	if !(ModelCloud{69.5}).disagrees(29.6) { // shown 70 against 30
		t.Error("compared unrounded")
	}
	if mergeModels(make([]map[int64]float64, 2)) != nil {
		t.Error("none fetched: want nil")
	}
	if !(ModelCloud{}).disagrees(100) { // the zero value reads 0%: callers check the hour exists
		t.Error("zero value")
	}
}

// Why names the costing terms worst first, with the share kept, and names
// nothing for a clear calm hour or one the forecast lacks.
func TestWhy(t *testing.T) {
	h := time.Date(2026, 12, 22, 20, 0, 0, 0, time.UTC)
	s := &Sky{Weather: map[int64]weather.HourWeather{
		h.Unix():                    {Cloud: 50, Temp: 5, DewPoint: 4.5, Wind: 5, Gust: 10, Precip: math.NaN()},
		h.Add(time.Hour).Unix():     {Cloud: 0, Temp: 10, DewPoint: 0, Wind: 5, Gust: 10, Precip: 0},
		h.Add(2 * time.Hour).Unix(): {Cloud: 10, Temp: 10, DewPoint: 0, Wind: 15, Gust: 35, Precip: 0.05},
	}}
	for _, c := range []struct {
		t    time.Time
		want string
	}{
		{h, "18% of a clear sky: dew spread 0.5 °C, cloud 50%"}, // dew 0.7 × saturated 0.5, cloud 0.5
		{h.Add(time.Hour), ""},
		{h.Add(2 * time.Hour), "28% of a clear sky: rain 0.1 mm, gusts 35 km/h, cloud 10%"}, // rain 0.5, gusts 0.625, cloud 0.9,
		{h.Add(-time.Hour), ""},
	} {
		if got := s.Why(c.t); got != c.want {
			t.Errorf("Why(%s) = %q, want %q", c.t.Format("15:04"), got, c.want)
		}
	}
	// CAMS's haze, as the score charges it: 10^(-0.8 × 1.086 × 0.5) of the SNR².
	s.AOD = map[int64]float64{h.Add(time.Hour).Unix(): atmos.TypicalAOD + 0.5}
	if got, want := s.Why(h.Add(time.Hour)), "37% of a clear sky: haze (AOD 0.60)"; got != want {
		t.Errorf("Why in haze = %q, want %q", got, want)
	}
}
