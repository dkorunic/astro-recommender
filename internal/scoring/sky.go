// SPDX-FileCopyrightText: 2026 Dinko Korunic <dinko.korunic@gmail.com>
// SPDX-License-Identifier: MIT

package scoring

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dkorunic/astro-recommender/internal/astro"
	"github.com/dkorunic/astro-recommender/internal/atmos"
	"github.com/dkorunic/astro-recommender/internal/config"
	"github.com/dkorunic/astro-recommender/internal/fetch"
	"github.com/dkorunic/astro-recommender/internal/weather"
)

// Sky holds everything about the night that does not depend on the target,
// sampled on a 1-minute grid (as in uptonight).
type Sky struct {
	Night        [2]time.Time // full night at -twilight's Sun limit; start/end may be clipped inside it
	Start, End   time.Time
	Weather      map[int64]weather.HourWeather
	Astro        map[int64]weather.AstroBlock
	Models       map[int64]ModelCloud // weather.Models' cloud per unix hour; display only, nil when not fetched
	Fog          map[int64]float64    // weather.Ensemble's fog chance per unix hour, %; display only, nil when not fetched
	Clear        map[int64]float64    // weather.Ensemble's clear chance per unix hour, %; display only, nil when not fetched
	Airport      *weather.Airport     // the nearest airport's report while the night is near or under way; display only, nil otherwise
	AOD          map[int64]float64    // aerosol optical depth at 550 nm per unix hour (CAMS)
	Grid         []time.Time
	LST          []float64 // local sidereal time per grid minute, degrees
	SinLST       []float64 // sin and cos of LST, so a fixed target's cos(hour angle) needs no Cos
	CosLST       []float64
	MoonPos      [][2]float64 // topocentric RA/Dec of date, degrees
	MoonUnit     [][3]float64 // astro.Unit of MoonPos, for the per-minute Moon separations
	MoonAlt      []float64
	Ext          []float64       // extinction per grid minute, mag per airmass, at 550 nm: ExtRayleigh + atmos.OzoneExtinction + ExtAerosol
	ExtRayleigh  []float64       // its Rayleigh part, which a filter band scales as λ⁻⁴
	ExtAerosol   []float64       // its aerosol part, scaled as λ^-1.3
	Haze         []float64       // mag at the zenith CAMS's aerosols dim a target past the typical (atmos.TypicalAOD at the site's height); 0 without CAMS, whose haze 7Timer's class weighs in Quality; nil in a hand-built Sky = none
	MoonLight    []atmos.Moon    // atmos.MoonLight per grid minute, dimmed by Eclipse
	Eclipse      []astro.Eclipse // astro.LunarEclipse per grid minute; nil when the Moon misses the Earth's shadow all window
	Quality      []float64       // clear-sky fraction x rain x dew x fog x gust x transparency, 1 = perfect
	Covered      []bool          // per grid minute, the weather forecast's own hour (else fillGaps' mean); nil in a hand-built Sky = all
	Temp         []float64       // air temperature per grid minute, °C: the forecast's, its mean where it has none, nightTemp without one
	Seeing       []float64       // zenith seeing per grid minute, FWHM arcsec at 500 nm: the upper-air estimate, else 7Timer's, else typicalSeeing
	Elevation    float64         // site elevation in m, from Open-Meteo; NaN if unknown
	AODElevation float64         // the ground AOD's column stands on, m (Forecast.AODElevation); NaN if unknown
	SunLon       float64         // the Sun's ecliptic longitude at mid-window, degrees, for the zodiacal light
	Illum        float64
	MoonPhase    float64 // phase angle in degrees at mid-window, 0 = full (MoonLight takes each minute's)
	MoonDist     float64 // geocentric distance in Earth radii at mid-window (MoonLight takes each minute's)
	MoonSep      float64 // uptonight: min separation in degrees = illumination %
	ZenithNL     float64 // site's moonless zenith sky brightness, nanoLamberts, Airglow included
	Airglow      float64 // nanoLamberts the solar cycle adds to the configured zenith (atmos.AirglowExcess); 0 when the flux is unknown
	RefNL        float64 // refZenithMag in nanoLamberts
	Comets       int     // comets added as targets
	CometsLost   bool    // the comet elements could not be fetched
}

// Forecast is the network input of BuildSky; the zero value (with NaN
// Elevation, see NoForecast) means none.
type Forecast struct {
	Weather   map[int64]weather.HourWeather
	Astro     map[int64]weather.AstroBlock
	Models    map[int64]ModelCloud
	Fog       map[int64]float64
	Clear     map[int64]float64
	AOD       map[int64]float64
	Elevation float64 // NaN if unknown
	// AODElevation is the ground AOD's column stands on (CAMS's cell, by
	// the IFS grid's orography), NaN if unknown: the site's own then.
	AODElevation float64
}

// ModelCloud is each of weather.Models' effective cloud cover (%) for an
// hour, NaN where that model has none.
type ModelCloud [len(weather.Models)]float64

// disagrees reports that a model's cloud differs from cloud, the scored
// forecast's, by weather.Disagree points or more, both rounded to the
// whole percent the tables show. Unexported: its zero value reads 0% and
// disagrees with any cloudy hour, so callers go through Sky.Disagrees.
func (m ModelCloud) disagrees(cloud float64) bool {
	for _, c := range m {
		if math.Abs(math.Round(c)-math.Round(cloud)) >= weather.Disagree { // NaN never does
			return true
		}
	}

	return false
}

// Disagrees reports that one of weather.Models disagrees with the scored
// cloud at hour t; false without both, since the zero ModelCloud reads 0%.
func (s *Sky) Disagrees(t time.Time) bool {
	m, ok := s.Models[t.Unix()]
	h, okW := s.Weather[t.Unix()]

	return ok && okW && m.disagrees(h.Cloud)
}

// NoForecast is a Forecast with nothing fetched: perfect sky, fixed extinction.
func NoForecast() Forecast { return Forecast{Elevation: math.NaN(), AODElevation: math.NaN()} }

// Site holds the forecast sources that depend on the site alone, for a
// session computing several nights (the terminal view's ← and →): 7Timer,
// which has no date, kept an hour, and the IFS grid cell's elevation. Its
// zero value asks every time, as a single run does.
type Site struct {
	Astro     *fetch.Memo[map[int64]weather.AstroBlock]
	Elevation *fetch.Memo[float64]
}

// NewSite returns a Site that remembers its sources.
func NewSite() Site {
	return Site{Astro: fetch.NewMemo[map[int64]weather.AstroBlock](), Elevation: fetch.NewMemo[float64]()}
}

// astroTTL is how long Site keeps 7Timer's forecast: its runs are 6-hourly,
// and the browser's proxy caches an hour too.
const astroTTL = time.Hour

// FetchForecast downloads the weather, upper-air profile, transparency and
// aerosol forecasts for [start, end) concurrently, as -no-weather and
// -extinction allow, the site's own through site. A failed source is a
// stderr warning and stays empty.
func FetchForecast(ctx context.Context, cfg *config.Config, start, end time.Time, site Site) Forecast {
	f := NoForecast()
	if cfg.NoWeather {
		return f
	}
	var wg sync.WaitGroup
	weatherElev, aodElev := math.NaN(), math.NaN()
	var profile map[int64][]weather.Level
	var profileErr error
	wg.Go(func() {
		var err error
		if f.Weather, weatherElev, err = weather.Forecast(ctx, cfg.Lat, cfg.Lon, start, end); err != nil {
			fmt.Fprintln(os.Stderr, "warning: no weather forecast:", err)
		}
	})
	models := make([]map[int64]float64, len(weather.Models))
	modelErrs := make([]error, len(weather.Models))
	for i, m := range weather.Models {
		wg.Go(func() {
			models[i], modelErrs[i] = weather.ModelCloud(ctx, m.Key, cfg.Lat, cfg.Lon, start, end)
		})
	}
	var fog, clearSky map[int64]float64
	var ensErr error
	wg.Go(func() {
		fog, clearSky, ensErr = weather.Ensemble(ctx, cfg.Lat, cfg.Lon, start, end)
	})
	wg.Go(func() {
		profile, profileErr = weather.Profile(ctx, cfg.Lat, cfg.Lon, start, end)
	})
	wg.Go(func() {
		var err error
		f.Astro, err = site.Astro.Get(ctx, astroTTL, func(ctx context.Context) (map[int64]weather.AstroBlock, error) {
			return weather.AstroForecast(ctx, cfg.Lat, cfg.Lon)
		})
		if err != nil {
			fmt.Fprintln(os.Stderr, "warning: no transparency forecast:", err)
		}
	})
	if !cfg.ExtinctionSet {
		wg.Go(func() {
			var err error
			if f.AOD, aodElev, err = weather.AerosolForecast(ctx, cfg.Lat, cfg.Lon, start, end); err != nil {
				fmt.Fprintln(os.Stderr, "warning: no aerosol forecast, typical aerosols:", err)
			}
		})
		wg.Go(func() {
			var err error
			f.AODElevation, err = site.Elevation.Get(ctx, 0, func(ctx context.Context) (float64, error) {
				return weather.GridElevation(ctx, cfg.Lat, cfg.Lon)
			})
			if err != nil {
				fmt.Fprintln(os.Stderr, "warning: aerosols not moved to the site's elevation:", err)
			}
		})
	}
	wg.Wait()
	mergeProfile(f.Weather, profile)
	// Shown only beside the surface forecast: without it, its warning says
	// all, and the models' own would repeat it.
	if f.Weather != nil {
		f.Models = mergeModels(models)
		for i, err := range modelErrs {
			if err != nil {
				fmt.Fprintf(os.Stderr, "warning: no %s cloud forecast to compare: %v\n", weather.Models[i].Label, err)
			}
		}
		f.Fog, f.Clear = fog, clearSky
		if ensErr != nil {
			fmt.Fprintln(os.Stderr, "warning: no ensemble fog and clear chance:", ensErr)
		}
	}
	if w := seeingWarning(f, profileErr, start, end); w != "" {
		fmt.Fprintln(os.Stderr, "warning:", w)
	}
	// The elevation alone gives extinction with typical aerosols, so the
	// weather forecast's (longer range) stands in when CAMS has none. An
	// explicit -extinction keeps it NaN: fixed extinction.
	if !cfg.ExtinctionSet {
		f.Elevation = aodElev
		if math.IsNaN(f.Elevation) {
			f.Elevation = weatherElev
		}
	}

	return f
}

// mergeModels joins the models' hourly cloud into one map, nil when none
// was fetched.
func mergeModels(models []map[int64]float64) map[int64]ModelCloud {
	var out map[int64]ModelCloud
	for i, m := range models {
		for t, c := range m {
			if out == nil {
				out = map[int64]ModelCloud{}
			}
			mc, ok := out[t]
			if !ok {
				for j := range mc {
					mc[j] = math.NaN()
				}
			}
			mc[i] = c
			out[t] = mc
		}
	}

	return out
}

// mergeProfile computes the seeing estimate of each hour the surface
// forecast has from the upper-air levels, once: the table and JSON read it
// through Weather. Without a surface forecast there is no table to show it
// in, so a profile then goes unused; the weather warning already says so.
func mergeProfile(w map[int64]weather.HourWeather, profile map[int64][]weather.Level) {
	for t, lv := range profile {
		if h, ok := w[t]; ok {
			h.Seeing = weather.Seeing(lv)
			w[t] = h
		}
	}
}

// seeingWarning is the stderr warning about the upper-air estimate, "" for
// none: 7Timer's class stands in for an hour without an estimate, so where
// it covers every hour a failed or thin profile says nothing; else the fetch
// error (profileErr) when the profile failed, else the hours without an
// estimate when there are any.
func seeingWarning(f Forecast, profileErr error, start, end time.Time) string {
	missing, needed := missingSeeing(f, start, end)
	switch {
	case needed == 0:
		return ""
	case profileErr != nil:
		return "no upper-air profile, no seeing estimate: " + profileErr.Error()
	case missing > 0:
		return fmt.Sprintf("no usable upper-air seeing estimate for %d of the %d hours without a 7Timer point", missing, needed)
	}

	return ""
}

// missingSeeing counts the hours of [start, end) whose SEEING cell falls
// back to the upper-air estimate (weather but no 7Timer point), and how many
// of them get none: the profile's only reader, so its gaps would otherwise
// show only as dashes (seeingWarning). A fetched profile may miss hours
// (the ECMWF range ends a day before best_match's, and a narrowed getRange
// covers one day), have too few levels, or give estimates Seeing rejects.
func missingSeeing(f Forecast, start, end time.Time) (int, int) {
	missing, needed := 0, 0
	for t := start.Truncate(time.Hour); t.Before(end); t = t.Add(time.Hour) {
		h, ok := f.Weather[t.Unix()]
		if _, astro := f.Astro[weather.AstroKey(t)]; !ok || astro {
			continue
		}
		needed++
		if h.Seeing == 0 {
			missing++
		}
	}

	return missing, needed
}

// eclipses returns astro.LunarEclipse per minute of grid, nil when the Moon
// misses the Earth's shadow throughout. The shadow reaches 1.59° from the
// antisolar point at most (the penumbra and the Moon's radius at perigee),
// and the Moon moves against it under 0.6°/h, so a night whose Moon at
// mid-window, illum lit (geocentric: (1 + cos d)/2 at d from the antisolar
// point), is farther than that and half the window's motion needs no look.
func eclipses(grid []time.Time, illum float64) []astro.Eclipse {
	if len(grid) == 0 {
		return nil
	}
	half := grid[len(grid)-1].Sub(grid[0]).Hours() / 2
	if math.Acos(max(-1, min(1, 2*illum-1)))/deg > 1.7+0.6*half {
		return nil
	}
	var out []astro.Eclipse
	for i, t := range grid {
		e := astro.LunarEclipse(t)
		if e.Phase == astro.NoEclipse {
			continue
		}
		if out == nil {
			out = make([]astro.Eclipse, len(grid))
			for j := range out {
				out[j].Light = 1
			}
		}
		out[i] = e
	}

	return out
}

// BuildSky samples the night [start, end) on a 1-minute grid with forecast
// f; it does no I/O.
func BuildSky(cfg *config.Config, f Forecast, start, end time.Time) Sky {
	s := Sky{
		Start: start, End: end, Weather: f.Weather, Astro: f.Astro, Models: f.Models, Fog: f.Fog, Clear: f.Clear, AOD: f.AOD, Elevation: f.Elevation, AODElevation: f.AODElevation,
		Grid: make([]time.Time, 0, end.Sub(start)/time.Minute+1),
	}
	for t := start; t.Before(end); t = t.Add(time.Minute) {
		s.Grid = append(s.Grid, t)
	}
	mid := s.Grid[len(s.Grid)/2]
	s.Illum = astro.MoonIllumination(mid)
	s.MoonSep = s.Illum * 100
	s.MoonPhase = astro.MoonPhaseAngle(mid)
	s.MoonDist = astro.MoonDistance(mid)
	s.SunLon = astro.SunLongitude(mid)
	s.Airglow = atmos.AirglowExcess(cfg.SolarFlux)
	s.ZenithNL = atmos.NanoLamberts(cfg.ZenithMag()) + s.Airglow
	s.RefNL = atmos.NanoLamberts(atmos.RefZenithMag)

	s.LST = make([]float64, len(s.Grid))
	s.MoonPos = make([][2]float64, len(s.Grid))
	s.MoonAlt = make([]float64, len(s.Grid))
	s.MoonUnit = make([][3]float64, len(s.Grid))
	s.SinLST, s.CosLST = make([]float64, len(s.Grid)), make([]float64, len(s.Grid))
	// The moonlight's phase angle and distance per minute: the phase moves
	// 0.5°/h, which near full fades the opposition surge (1.35 at 0°, none
	// at 7°) within a night; MoonPhase and MoonDist stay mid-window's, for
	// the header and JSON.
	phase, dist := make([]float64, len(s.Grid)), make([]float64, len(s.Grid))
	for i, t := range s.Grid {
		s.LST[i] = astro.LST(t, cfg.Lon)
		s.SinLST[i], s.CosLST[i] = math.Sincos(s.LST[i] * deg)
		s.MoonPos[i][0], s.MoonPos[i][1], phase[i], dist[i] = astro.MoonSky(t, cfg.Lat, cfg.Lon)
		s.MoonUnit[i] = astro.Unit(s.MoonPos[i][0], s.MoonPos[i][1])
		s.MoonAlt[i] = astro.Altitude(s.MoonPos[i][0], s.MoonPos[i][1], t, cfg.Lat, cfg.Lon)
	}
	s.Eclipse = eclipses(s.Grid, s.Illum)

	s.Quality = make([]float64, len(s.Grid))
	s.Ext = make([]float64, len(s.Grid))
	s.ExtRayleigh, s.ExtAerosol, s.Haze = make([]float64, len(s.Grid)), make([]float64, len(s.Grid)), make([]float64, len(s.Grid))
	s.MoonLight = make([]atmos.Moon, len(s.Grid))
	// Weather and transparency per minute; ok marks the minutes each forecast covers.
	sky, skyOK := make([]float64, len(s.Grid)), make([]bool, len(s.Grid))
	s.Temp = make([]float64, len(s.Grid))
	s.Seeing = make([]float64, len(s.Grid))
	transp, transpOK := make([]float64, len(s.Grid)), make([]bool, len(s.Grid))
	for i, t := range s.Grid {
		s.Ext[i] = s.ExtinctionAt(t, cfg.Extinction)
		s.ExtRayleigh[i], s.ExtAerosol[i] = s.extinctionParts(t, cfg.Extinction)
		s.Haze[i] = s.hazeAt(t)
		s.MoonLight[i] = atmos.MoonLight(s.Ext[i], s.ExtRayleigh[i], s.ExtAerosol[i], s.MoonAlt[i], phase[i], dist[i])
		if s.Eclipse != nil {
			s.MoonLight[i].NL *= s.Eclipse[i].Light
		}
		// Cloud, temperature, dew point, wind, the upper-air seeing and the
		// aerosols (camsAt) are Open-Meteo's values at the hour, so a minute takes the nearest
		// hour's (a cloud bank arrives half an hour sooner than read from the
		// hour before); gusts and rain are over the hour that starts at the
		// key (hourly.weather shifts them), so the minute's own hour, its
		// gust capped against that hour's wind as the forecast table shows it.
		if h, at, ok := s.hoursAt(t); ok {
			sky[i] = 1
			for _, k := range weatherTerms(h, at) {
				sky[i] *= k
			}
			s.Temp[i] = at.Temp
			skyOK[i] = true
		}
		// Transparency: CAMS's aerosols already dim the target, by the
		// airmass (Ext) and at the zenith (Haze); 7Timer's class, its haze
		// too, would count them twice, so it weighs only the hours without
		// CAMS (-extinction, a failed or out-of-range fetch).
		a, astroOK := s.Astro[weather.AstroKey(t)]
		switch _, cams := s.camsAt(t); {
		case cams:
			transp[i], transpOK[i] = 1, true
		case astroOK:
			transp[i], transpOK[i] = ramp(float64(a.Transparency), 1, 8, 0.5), true
		}
		// Seeing: the upper-air estimate, calibrated against DIMMs, else
		// 7Timer's class, else typicalSeeing.
		s.Seeing[i] = cmp.Or(s.forecastSeeing(t), typicalSeeing)
	}
	fillGaps("weather", sky, skyOK, len(s.Weather) > 0, end.Sub(start))
	s.Covered = skyOK
	fillTemp(s.Temp, skyOK)
	fillGaps("transparency", transp, transpOK, len(s.Astro) > 0, end.Sub(start))
	for i := range s.Quality {
		s.Quality[i] = sky[i] * transp[i]
	}

	return s
}

// fillGaps gives the minutes a forecast does not cover (ok false) the covered
// minutes' mean, not a perfect sky that would favour targets up only then,
// and warns about them when a forecast was fetched. Without any coverage
// every minute is perfect (1): silently without a forecast (-no-weather,
// failed fetch), with a warning when the fetched one misses the whole window
// (7Timer has no date parameter, so a -date past its ~3 days gets a forecast
// for other nights). 7Timer ends sooner than Open-Meteo, so their gaps differ.
func fillGaps(what string, v []float64, ok []bool, fetched bool, window time.Duration) {
	var sum float64
	var n int
	for i := range v {
		if ok[i] {
			sum += v[i]
			n++
		}
	}
	mean := 1.0
	if n > 0 {
		mean = sum / float64(n)
	}
	for i := range v {
		if !ok[i] {
			v[i] = mean
		}
	}
	switch {
	case !fetched || n == len(v):
	case n == 0:
		fmt.Fprintf(os.Stderr, "warning: the %s forecast does not cover the %s window; perfect sky assumed\n",
			what, hm(window))
	default:
		fmt.Fprintf(os.Stderr, "warning: no %s forecast for %s of the %s window; those hours get the rest's mean (%.0f%%)\n",
			what, hm(time.Duration(len(v)-n)*time.Minute), hm(window), 100*mean)
	}
}

// maxGustFactor caps a forecast gust at this many times the mean wind:
// Open-Meteo's gust over the hour runs a median 2.5x the 10 m wind at
// lowland and Paranal points, but 4.8x at La Palma's and 10.6x at Mauna
// Kea's, where the grid's gust parameterisation, not the summit's air,
// makes 30-50 km/h gusts in a 5-10 km/h breeze.
// ponytail: one factor for every site; measured gusts would calibrate it.
const maxGustFactor = 3

// fogClear and fogBad bound the visibility ramp, m: mist (WMO, under 5 km)
// starts to cost frames, fog (under 1 km) all of them.
// ponytail: model visibility is weak on radiation fog; the saturation ramp
// on the dew-point spread is the other half of the fog test.
const (
	fogClear = 5000
	fogBad   = 1000
)

// gustFree is the gust below which the sky factor loses nothing.
const gustFree = 20

// Gust is the gust the sky factor counts: the forecast's, at most
// maxGustFactor times the mean wind, but never capped below gustFree, where
// the cap would change no score and only misreport a calm hour's gusts.
// The forecast table and JSON show it.
func Gust(g, wind float64) float64 { return min(g, max(maxGustFactor*wind, gustFree)) }

// typicalSeeing is the zenith seeing (FWHM arcsec) assumed for the minutes
// neither 7Timer nor the upper-air estimate covers.
// ponytail: one value for every site; amateur sites see 2-3".
const typicalSeeing = 2.5

// nightTemp is the air temperature (°C) assumed without a forecast, for the
// dark current of an uncooled camera.
// ponytail: one value for every site and season; the forecast's replaces it.
const nightTemp = 10.0

// fillTemp gives the minutes the forecast does not cover (ok false) the
// covered minutes' mean temperature, or nightTemp without any; fillGaps has
// already warned about them.
func fillTemp(temp []float64, ok []bool) {
	var sum float64
	var n int
	for i, t := range temp {
		if ok[i] {
			sum += t
			n++
		}
	}
	mean := nightTemp
	if n > 0 {
		mean = sum / float64(n)
	}
	for i := range temp {
		if !ok[i] {
			temp[i] = mean
		}
	}
}

// The terms of a minute's weather factor, in the order BuildSky multiplies
// them (the order keeps scores bit for bit).
const (
	termCloud = iota
	termDew
	termSaturated
	termGust
	termVisibility
	termRain
	numTerms
)

// weatherTerms is what each forecast value keeps of a clear sky (0-1) for a
// minute reading own (gusts, rain: its hour's) and at (the nearest hour's).
// ponytail: guessed ramps; dew (spread 4 -> 1 °C) and gusts (20 -> 40 km/h)
// cost up to 30% and 50% of usable frames; saturated air (spread 1 -> 0 °C),
// fog, and visibility (fogClear -> fogBad m), and rain (0 -> RainGate mm in
// the hour) all of them, whatever the cloud layers say. Like cloud they weigh
// the score only: FOTO and the observable runs are geometric.
func weatherTerms(own, at weather.HourWeather) [numTerms]float64 {
	spread := at.Temp - at.DewPoint
	k := [numTerms]float64{
		termCloud:      1 - at.Cloud/100,
		termDew:        ramp(spread, 4, 1, 0.7),
		termSaturated:  ramp(spread, 1, 0, 0),
		termGust:       ramp(Gust(own.Gust, own.Wind), gustFree, 40, 0.5),
		termVisibility: 1,
		termRain:       1,
	}
	if at.Visibility > 0 { // 0 (unknown) does not gate
		k[termVisibility] = ramp(at.Visibility, fogClear, fogBad, 0)
	}
	if own.Precip > 0 { // NaN (unknown) does not gate
		k[termRain] = ramp(own.Precip, 0, weather.RainGate, 0)
	}

	return k
}

// Why names what costs the forecast hour starting at t, worst first, with
// the share of a clear sky it keeps: "12% of a clear sky: cloud 84%, dew
// spread 0.9 °C". It reads the hour's first minute as BuildSky does; "" when
// the forecast lacks the hour or nothing costs it. Display only.
func (s *Sky) Why(t time.Time) string {
	own, at, ok := s.hoursAt(t)
	if !ok {
		return ""
	}
	k := weatherTerms(own, at)
	type cost struct {
		what string
		keep float64
	}
	costs := []cost{
		{fmt.Sprintf("cloud %.0f%%", at.Cloud), k[termCloud]},
		{fmt.Sprintf("dew spread %.1f °C", at.Temp-at.DewPoint), k[termDew] * k[termSaturated]},
		{fmt.Sprintf("gusts %.0f km/h", Gust(own.Gust, own.Wind)), k[termGust]},
		{fmt.Sprintf("visibility %.1f km", at.Visibility/1000), k[termVisibility]},
		{fmt.Sprintf("rain %.1f mm", own.Precip), k[termRain]},
	}
	keep := 1.0
	for _, v := range k {
		keep *= v
	}
	_, cams := s.camsAt(t)
	if a, ok := s.Astro[weather.AstroKey(t)]; ok && !cams {
		tr := ramp(float64(a.Transparency), 1, 8, 0.5)
		costs, keep = append(costs, cost{fmt.Sprintf("transparency %d/8", a.Transparency), tr}), keep*tr
	}
	if haze := math.Pow(10, -0.8*s.hazeAt(t)); haze < 1 { // squared, as a faint object's SNR²
		costs, keep = append(costs, cost{fmt.Sprintf("haze (AOD %.2f)", s.aodAt(t)), haze}), keep*haze
	}
	if seeing := s.forecastSeeing(t); seeing >= MaxSeeing {
		costs = append(costs, cost{fmt.Sprintf("seeing %.1f\"", seeing), 0})
	}
	costs = slices.DeleteFunc(costs, func(c cost) bool { return c.keep >= 0.995 }) // rounds to 100%
	if len(costs) == 0 {
		return ""
	}
	slices.SortStableFunc(costs, func(a, b cost) int { return cmp.Compare(a.keep, b.keep) })
	what := make([]string, len(costs))
	for i, c := range costs {
		what[i] = c.what
	}

	return fmt.Sprintf("%.0f%% of a clear sky: %s", 100*keep, strings.Join(what, ", "))
}

// ramp returns 1 when v is at or on the good side of good, floor at or beyond
// bad, and interpolates linearly between. good and bad may be in either order.
func ramp(v, good, bad, floor float64) float64 {
	f := max(0, min(1, (v-good)/(bad-good)))

	return 1 - f*(1-floor)
}

// MinQuality is the Quality below which a minute is no use for imaging:
// four fifths of the sky clouded, or rain, dew and gusts as bad.
const MinQuality = 0.2

// MaxSeeing is the zenith seeing, FWHM arcseconds (Sky.Seeing), from which
// a minute is no use for imaging either.
const MaxSeeing = 4.0

// MinUsable is the shortest unbroken stretch of usable minutes worth a
// session; a window shorter than it needs to be usable throughout.
const MinUsable = time.Hour

// Clouded reports that the forecast leaves no MinUsable stretch of the
// window at MinQuality or better, so no target is really observable
// whatever its geometry. Without a forecast Quality is 1 and it is false;
// minutes the forecast does not cover count as usable, since their Quality
// is only the covered minutes' mean.
func (s *Sky) Clouded() bool {
	return !s.usable(func(i int) bool { return s.unknown(i) || s.Quality[i] >= MinQuality })
}

// Washout reports that no MinUsable stretch of the window is usable: at
// MinQuality or better and with seeing under MaxSeeing (a Sky without
// Seeing judges the weather alone). Clouded says whether the weather alone
// does it.
func (s *Sky) Washout() bool {
	return !s.usable(func(i int) bool {
		return s.unknown(i) || s.Quality[i] >= MinQuality && (i >= len(s.Seeing) || s.Seeing[i] < MaxSeeing)
	})
}

// UsableNeed is the unbroken usable minutes Clouded and Washout ask for:
// MinUsable's, or every minute of a shorter window.
func (s *Sky) UsableNeed() int { return min(int(MinUsable/time.Minute), len(s.Quality)) }

// LastHour is the last forecast hour the window's minutes read: the hour
// the last minute rounds to when the forecast has it (BuildSky takes cloud
// and aerosols from the nearest hour), which starts at or after End, else the
// last minute's own. Before Start's hour for an empty grid.
func (s *Sky) LastHour() time.Time {
	if len(s.Grid) == 0 {
		return s.Start.Truncate(time.Hour).Add(-time.Hour)
	}
	last := s.Grid[len(s.Grid)-1]
	if r := last.Round(time.Hour); r.After(last) {
		_, cloud := s.Weather[r.Unix()]
		if _, aerosols := s.AOD[r.Unix()]; cloud || aerosols {
			return r
		}
	}

	return last.Truncate(time.Hour)
}

// Conditions is the forecast as one minute reads it: Cloud in %, Seeing in
// arcseconds (0 unknown), Precip in mm over the minute's hour. Cloud and
// Precip are NaN when unknown.
type Conditions struct {
	Cloud, Seeing, Precip float64
}

// ConditionsAt is what BuildSky reads for minute t, before any gap filling.
func (s *Sky) ConditionsAt(t time.Time) Conditions {
	c := Conditions{Cloud: math.NaN(), Seeing: s.forecastSeeing(t), Precip: math.NaN()}
	if own, at, ok := s.hoursAt(t); ok {
		c.Cloud, c.Precip = at.Cloud, own.Precip
	}

	return c
}

// ExtinctionAt returns the extinction for time t: from its (camsAt) aerosol
// optical depth when known, typicalAOD when only the elevation is known,
// and fallback otherwise (or when -extinction was given, as elevation is NaN then).
func (s *Sky) ExtinctionAt(t time.Time, fallback float64) float64 {
	if math.IsNaN(s.Elevation) {
		return fallback
	}

	return atmos.ExtinctionCoeff(s.Elevation, s.aodAt(t))
}

// hoursAt is the forecast a minute reads: the hour that contains it, for
// what is summed over an hour (gusts, rain), and the nearest, for what is
// the value at the hour (cloud, temperature, dew point, wind), the hour that
// contains it where the forecast lacks the nearest. False without the former.
func (s *Sky) hoursAt(t time.Time) (weather.HourWeather, weather.HourWeather, bool) {
	own, ok := s.Weather[t.Truncate(time.Hour).Unix()]
	if !ok {
		return own, own, false
	}
	if n, ok := s.Weather[t.Round(time.Hour).Unix()]; ok {
		return own, n, true
	}

	return own, own, true
}

// forecastSeeing is a minute's seeing: the nearest hour's upper-air estimate,
// else its own hour's, else 7Timer's class; 0 when none is known.
func (s *Sky) forecastSeeing(t time.Time) float64 {
	seeing := s.Weather[t.Truncate(time.Hour).Unix()].Seeing
	if n, ok := s.Weather[t.Round(time.Hour).Unix()]; ok && n.Seeing > 0 {
		seeing = n.Seeing
	}
	if a, ok := s.Astro[weather.AstroKey(t)]; ok && seeing == 0 {
		seeing = weather.SeeingArcsec(a.Seeing)
	}

	return seeing
}

// extinctionParts returns the Rayleigh and aerosol parts of ExtinctionAt,
// which a filter band scales by its wavelength; a fixed coefficient is
// split by atmos.SplitExtinction.
func (s *Sky) extinctionParts(t time.Time, fallback float64) (float64, float64) {
	if math.IsNaN(s.Elevation) {
		return atmos.SplitExtinction(fallback)
	}

	return atmos.RayleighExtinction(s.Elevation), atmos.AerosolExtinction(s.aodAt(t))
}

// ozone returns minute i's ozone part of Ext, which a filter band keeps
// whole: atmos.OzoneExtinction, or all of Ext when a fixed -extinction is
// below it (atmos.SplitExtinction then leaves no Rayleigh or aerosol part),
// so that no band is dimmed more than the unfiltered light.
func (s *Sky) ozone(i int) float64 {
	return min(atmos.OzoneExtinction, s.Ext[i])
}

// camsAt returns CAMS's aerosol optical depth for time t, a value at the
// hour like the cloud: the nearest hour's, else that of the hour that contains
// t; false without either.
func (s *Sky) camsAt(t time.Time) (float64, bool) {
	if aod, ok := s.AOD[t.Round(time.Hour).Unix()]; ok {
		return aod, true
	}
	aod, ok := s.AOD[t.Truncate(time.Hour).Unix()]

	return aod, ok
}

// aodAt returns the aerosol optical depth above the site at time t: CAMS's
// over the ground of its cell (AODElevation; the site's when unknown, as
// it was before), else TypicalAOD over sea level, each thinned by
// atmos.AerosolAbove for the height the site stands above it.
func (s *Sky) aodAt(t time.Time) float64 {
	if aod, ok := s.camsAt(t); ok {
		if math.IsNaN(s.AODElevation) {
			return aod
		}

		return atmos.AerosolAbove(aod, s.Elevation-s.AODElevation)
	}

	return atmos.AerosolAbove(atmos.TypicalAOD, s.Elevation)
}

// hazeAt is Sky.Haze at time t: what CAMS's aerosols take at the zenith, mag,
// past typical ones at the site's height. Typical air is the score's perfect
// night, so ordinary nights lose nothing and cleaner ones gain nothing.
func (s *Sky) hazeAt(t time.Time) float64 {
	if _, cams := s.camsAt(t); !cams || math.IsNaN(s.Elevation) {
		return 0
	}

	return max(0, atmos.AerosolExtinction(s.aodAt(t)-atmos.AerosolAbove(atmos.TypicalAOD, s.Elevation)))
}

// hm formats a duration as the report's header does, "10h 05m".
func hm(d time.Duration) string {
	m := int(d.Round(time.Minute) / time.Minute)

	return fmt.Sprintf("%dh %02dm", m/60, m%60)
}

// usable reports whether ok holds for MinUsable of consecutive grid
// minutes, or for every minute of a shorter window; true for an empty
// Quality (a hand-built Sky), which judges nothing.
func (s *Sky) usable(ok func(i int) bool) bool {
	need := s.UsableNeed()
	run := 0
	for i := range s.Quality {
		if !ok(i) {
			run = 0

			continue
		}
		if run++; run >= need {
			return true
		}
	}

	return need == 0
}

// unknown reports that the weather forecast does not cover minute i.
func (s *Sky) unknown(i int) bool { return i < len(s.Covered) && !s.Covered[i] }
