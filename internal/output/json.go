// SPDX-FileCopyrightText: 2026 Dinko Korunic <dinko.korunic@gmail.com>
// SPDX-License-Identifier: MIT

package output

import (
	"encoding/json"
	"math"
	"os"
	"slices"
	"time"

	"github.com/dkorunic/astro-recommender/internal/astro"
	"github.com/dkorunic/astro-recommender/internal/atmos"
	"github.com/dkorunic/astro-recommender/internal/config"
	"github.com/dkorunic/astro-recommender/internal/plan"
	"github.com/dkorunic/astro-recommender/internal/scoring"
	"github.com/dkorunic/astro-recommender/internal/weather"
)

// The -json report: what the tables show, in machine units (degrees,
// arcminutes, RFC 3339 times in -tz). Unknown values are left out. Field
// order is reading order, not alignment (betteralign:ignore).
type report struct { // betteralign:ignore
	Location location         `json:"location"`
	Window   window           `json:"window"`
	Moon     moon             `json:"moon"`
	Sky      sky              `json:"sky"`
	Airport  *airport         `json:"airport,omitempty"` // only while the night is near or under way
	Frame    *frame           `json:"frame,omitempty"`   // with framing only
	Forecast []map[string]any `json:"forecast,omitempty"`
	// Conditions is the forecast as the night's minutes read it, joined where
	// nothing changes: what the score used, unlike Forecast's hours.
	Conditions []conditions `json:"conditions,omitempty"`
	Plan       []slot       `json:"plan,omitempty"`
	Targets    []target     `json:"targets"`
}

type location struct { // betteralign:ignore
	Lat      float64 `json:"lat"`
	Lon      float64 `json:"lon"`
	Place    string  `json:"place,omitempty"`
	TimeZone string  `json:"timeZone"`
}

type window struct {
	Start    time.Time `json:"start"`
	End      time.Time `json:"end"`
	Dusk     time.Time `json:"dusk"`
	Dawn     time.Time `json:"dawn"`
	Twilight string    `json:"twilight"`
}

type span struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

type moon struct { // betteralign:ignore
	Illumination  float64  `json:"illumination"`
	PhaseAngle    float64  `json:"phaseAngle"`
	MinSeparation float64  `json:"minSeparation"`
	Up            []span   `json:"up"`                // when it is above the horizon within the window
	Eclipse       *eclipse `json:"eclipse,omitempty"` // a lunar eclipse within the window
}

// eclipse is the stretches of the window the Moon is in the Earth's
// penumbra, the umbra (partly or wholly) and wholly in the umbra.
type eclipse struct { // betteralign:ignore
	Penumbral *span `json:"penumbral,omitempty"`
	Umbral    *span `json:"umbral,omitempty"`
	Total     *span `json:"total,omitempty"`
}

// airport is the nearest airport's METAR (weather.Airport): low is broken or
// overcast cloud below 5000 ft, sky obscured or fog; it sees nothing higher.
type airport struct { // betteralign:ignore
	Station  string    `json:"station"`
	Name     string    `json:"name,omitempty"`
	Distance float64   `json:"distanceKm"`
	Observed time.Time `json:"observed"`
	Low      bool      `json:"low"`
	Reason   string    `json:"reason,omitempty"` // the groups that make it low
	Raw      string    `json:"raw"`
}

type sky struct { // betteralign:ignore
	ZenithMag  float64    `json:"zenithMag"`
	Bortle     int        `json:"bortle,omitempty"`
	SQM        float64    `json:"sqm,omitempty"`
	SQMSource  string     `json:"sqmSource,omitempty"`
	SolarFlux  float64    `json:"solarFlux,omitempty"`  // sfu, the night's monthly 10.7 cm flux; absent when unknown or skipped
	SolarBasis string     `json:"solarBasis,omitempty"` // what solarFlux is: monthly mean, 30-day mean or NOAA prediction
	AirglowMag float64    `json:"airglowMag,omitempty"` // the zenith's change from the solar cycle, mag/arcsec²; negative is brighter
	Extinction [2]float64 `json:"extinction"`           // min and max over the window, mag per airmass
	Filter     *filter    `json:"filter,omitempty"`
	// Washout is scoring.Sky.Washout: no hour of the window clear enough with
	// seeing under 4", so the text report lists no target (these still do);
	// WashoutReason "cloud" when the weather alone does it, else "seeing".
	Washout       bool   `json:"washout"`
	WashoutReason string `json:"washoutReason,omitempty"`
}

type filter struct { // betteralign:ignore
	Mode      string             `json:"mode"`                // the -filter list: dual, tri, quad, ha, oiii, sii, cls, lpro, comma-separated
	Bandwidth float64            `json:"bandwidth,omitempty"` // nm, each line filter band; absent with only cls/lpro or a built-in filter
	Bands     map[string]float64 `json:"bands,omitempty"`     // nm by line (ha, oiii, sii, hb): a -scope's built-in filter's bands, in place of bandwidth
	FRatio    float64            `json:"fRatio,omitempty"`    // -filter-std: the beam whose angles shift standard line filters' bands; absent for filters made for it
}

type frame struct {
	Camera   string  `json:"camera,omitempty"`    // -camera's or -scope's chip preset, e.g. "IMX571 colour"
	Scope    string  `json:"scope,omitempty"`     // -scope's, e.g. "ZWO Seestar S50 (IMX462)"
	Mount    string  `json:"mount"`               // altaz, derotated or eq
	Sampling string  `json:"sampling"`            // "well sampled" at 2-3 pixels
	FOVLong  float64 `json:"fovLong"`             // arcminutes
	FOVShort float64 `json:"fovShort"`            // arcminutes
	Scale    float64 `json:"scale"`               // arcseconds per pixel
	FWHM     float64 `json:"fwhm"`                // the night's star, arcseconds
	Pixels   float64 `json:"pxPerFwhm"`           // pixels across it
	Mosaic   int     `json:"maxPanels,omitempty"` // -mosaic, when above 1
	Rotate   bool    `json:"rotate,omitempty"`
}

type slot struct { // betteralign:ignore
	span

	Name    string    `json:"name,omitempty"` // empty: no target
	Score   float64   `json:"score,omitempty"`
	PeakAlt *float64  `json:"peakAlt,omitempty"` // nil without a target; a peak of 0° is still shown
	PeakAt  time.Time `json:"peakAt,omitzero"`
	Filter  string    `json:"filter,omitempty"` // the target's FILTER
}

type target struct { // betteralign:ignore
	Rank          int               `json:"rank"`
	Name          string            `json:"name"`
	Description   string            `json:"description,omitempty"`
	Type          string            `json:"type"`
	Constellation string            `json:"constellation"`
	Comet         bool              `json:"comet,omitempty"`
	RA            float64           `json:"ra"`  // J2000 degrees, a comet's too (J2000)
	Dec           float64           `json:"dec"` // J2000 degrees
	Size          *float64          `json:"size,omitempty"`
	Minor         *float64          `json:"minor,omitempty"`
	Mag           *float64          `json:"mag,omitempty"`
	BMag          *float64          `json:"bmag,omitempty"`
	Foto          float64           `json:"foto"`
	Score         float64           `json:"score"`
	Frame         float64           `json:"frame"`
	Observable    run               `json:"observable"`
	MaxAlt        float64           `json:"maxAlt"`
	MaxAt         time.Time         `json:"maxAt"`
	SkyMag        float64           `json:"skyMag"`
	SB            *float64          `json:"surfaceBrightness,omitempty"`
	SBEstimated   bool              `json:"surfaceBrightnessEstimated,omitempty"`
	BrightStar    *StarInfo         `json:"brightStar,omitempty"` // the STAR column's
	Px            *float64          `json:"px,omitempty"`
	Mosaic        *mosaic           `json:"mosaic,omitempty"` // more than one panel only
	Filter        string            `json:"filter,omitempty"` // the -filter choice that scored best; none helped when absent
	Subs          *scoring.Estimate `json:"subs,omitempty"`   // with framing: the sub-exposure estimate
}

type mosaic struct { // betteralign:ignore
	Cols int `json:"cols"`
	Rows int `json:"rows"`
}

type run struct { // betteralign:ignore
	span // the longest

	Runs  int    `json:"runs"`
	Spans []span `json:"spans"` // every run, in time order
}

// conditions is scoring.Conditions over a stretch of the window. Unknown
// values are left out.
type conditions struct { // betteralign:ignore
	span

	Cloud  *float64 `json:"cloud,omitempty"`
	Seeing *float64 `json:"seeingArcsec,omitempty"`
	Precip *float64 `json:"precipitation,omitempty"`
}

// JSON prints the whole report as one JSON document instead of the tables.
func JSON(cfg *config.Config, s *scoring.Sky, place string, slots []plan.Slot, results []scoring.Result) error {
	r := report{
		Location: location{Place: place, TimeZone: cfg.Loc.String(), Lat: cfg.Lat, Lon: cfg.Lon},
		Window:   window{Start: s.Start, End: s.End, Dusk: s.Night[0], Dawn: s.Night[1], Twilight: cfg.Twilight},
		Moon:     moon{Up: moonUp(s), Illumination: s.Illum, MinSeparation: s.MoonSep, PhaseAngle: s.MoonPhase, Eclipse: eclipseJSON(s)},
		Sky: sky{
			ZenithMag: cfg.ZenithMag(), SQM: cfg.SQM, SQMSource: cfg.SQMSource,
			SolarFlux: cfg.SolarFlux, SolarBasis: cfg.SolarBasis,
			Extinction: [2]float64{slices.Min(s.Ext), slices.Max(s.Ext)},
		},
		Targets: []target{},
	}
	if cfg.SolarFlux > 0 {
		r.Sky.AirglowMag = airglowMag(s)
	}
	if a := s.Airport; a != nil {
		r.Airport = &airport{Station: a.Station, Name: a.Name, Distance: math.Round(a.KM*10) / 10, Observed: a.Time.In(cfg.Loc), Low: a.Low, Reason: a.Reason, Raw: a.Raw}
	}
	if cfg.SQM != 0 {
		r.Sky.Bortle = atmos.BortleClass(cfg.SQM)
	} else {
		r.Sky.Bortle = cfg.Bortle
	}
	if cfg.Filter != "" {
		r.Sky.Filter = &filter{Mode: cfg.Filter}
		if cfg.LineFilter() {
			r.Sky.Filter.Bandwidth, r.Sky.Filter.FRatio = cfg.FilterNM, cfg.FRatio
			if cfg.BuiltInBands() {
				r.Sky.Filter.Bandwidth, r.Sky.Filter.Bands = 0, map[string]float64{}
				widths := cfg.BandWidths()
				for _, l := range filterLines(cfg) {
					r.Sky.Filter.Bands[lineKeys[l]] = widths[l]
				}
			}
		}
	}
	if cfg.Framing {
		r.Frame = &frame{FOVLong: cfg.FOVLong, FOVShort: cfg.FOVShort, Scale: cfg.Scale, Rotate: cfg.Rotate, Camera: cfg.CameraLabel(), Scope: cfg.ScopeLabel(), Mount: cfg.Mount}
		if cfg.Mosaic > 1 {
			r.Frame.Mosaic = cfg.Mosaic
		}
		sampling := s.Sampling(cfg)
		r.Frame.FWHM, r.Frame.Pixels, r.Frame.Sampling = sampling.FWHM, sampling.Pixels, sampling.Verdict
	}
	r.Sky.WashoutReason = washoutReason(s)
	r.Sky.Washout = r.Sky.WashoutReason != ""
	for t := s.Start.Truncate(time.Hour); forecastFetched(s) && !t.After(s.LastHour()); t = t.Add(time.Hour) {
		own := ownHour(s, t)
		hour := map[string]any{"hour": t.In(cfg.Loc)}
		if extinctionRead(s, t) {
			hour["extinction"] = s.ExtinctionAt(t, cfg.Extinction)
		}
		if h, ok := s.Weather[t.Unix()]; ok {
			hour["cloud"], hour["low"], hour["mid"], hour["high"] = h.Cloud, h.Low, h.Mid, h.High
			modelClouds(hour, s, t)
			hour["dewSpread"] = h.Temp - h.DewPoint
			if f, ok := s.Fog[t.Unix()]; ok {
				hour["fogChance"] = f
			}
			if c, ok := s.Clear[t.Unix()]; ok {
				hour["clearChance"] = c
			}
			if own {
				hour["wind"] = h.Wind
				gustRain(hour, h)
			}
			if h.Seeing > 0 {
				hour["seeingArcsec"] = math.Round(h.Seeing*100) / 100
			}
		}
		if a, ok := s.Astro[weather.AstroKey(t)]; ok {
			hour["transparency"] = a.Transparency
			if own {
				hour["seeing"] = weather.SeeingLabel(a.Seeing)
			}
		}
		r.Forecast = append(r.Forecast, hour)
	}
	r.Conditions = conditionsJSON(s)
	for _, p := range slots {
		sl := slot{span: span{p.Start, p.End}}
		if p.Result != nil {
			sl.Name, sl.Score, sl.PeakAlt, sl.PeakAt, sl.Filter = p.Result.Name, p.Score, &p.PeakAlt, p.PeakAt, p.Result.Filter
		}
		r.Plan = append(r.Plan, sl)
	}
	shown := results[:min(cfg.Top, len(results))]
	bright := BrightStars(cfg, s, shown)
	for i, res := range shown {
		ra, dec := J2000(s, res.Target) // a comet's listed position is of date
		tg := target{
			Rank: i + 1, Name: res.Name, Description: res.Description, Type: res.Type, Constellation: res.Constellation,
			RA: ra, Dec: dec, Foto: res.Foto, Score: res.Score, Frame: res.Frame, MaxAlt: res.MaxAlt, MaxAt: res.MaxAt,
			SkyMag: res.SkyMag, Comet: res.Track != nil, Filter: res.Filter,
			Observable: run{Runs: res.Runs, span: span{res.RunFrom, res.RunTo}, Spans: obsSpans(s, res.Obs)},
		}
		if res.HasSize() {
			// What the frame holds: the object, or its core.
			major, minor := res.FrameAxes()
			tg.Size = &major
			if minor < major {
				tg.Minor = &minor
			}
			if cfg.Framing {
				px := major * 60 / cfg.Scale
				tg.Px = &px
			}
		}
		if res.HasMag() {
			tg.Mag = &res.Mag
		}
		if res.BMag > 0 {
			tg.BMag = &res.BMag
		}
		tg.Subs = res.Exposure
		tg.BrightStar = bright[i]
		if m := res.Mosaic; m.Panels() > 1 {
			tg.Mosaic = &mosaic{Cols: m.Cols, Rows: m.Rows}
		}
		if sb, estimated := res.SurfaceBrightness(); sb > 0 {
			tg.SB, tg.SBEstimated = &sb, estimated
		}
		r.Targets = append(r.Targets, tg)
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")

	return enc.Encode(r)
}

// conditionsJSON joins the window's minutes where their forecast is the same;
// nil when no forecast was fetched.
func conditionsJSON(s *scoring.Sky) []conditions {
	if !forecastFetched(s) {
		return nil
	}
	var out []conditions
	var last scoring.Conditions
	for i, t := range s.Grid {
		to := s.End
		if i+1 < len(s.Grid) {
			to = s.Grid[i+1]
		}
		c := s.ConditionsAt(t)
		if i > 0 && sameValue(c.Cloud, last.Cloud) && c.Seeing == last.Seeing && sameValue(c.Precip, last.Precip) {
			out[len(out)-1].To = to

			continue
		}
		last = c
		out = append(out, conditions{span: span{t, to}, Cloud: known(c.Cloud), Precip: known(c.Precip)})
		if c.Seeing > 0 {
			seeing := math.Round(c.Seeing*100) / 100
			out[len(out)-1].Seeing = &seeing
		}
	}

	return out
}

func sameValue(a, b float64) bool { return a == b || (math.IsNaN(a) && math.IsNaN(b)) }

// known is a pointer to x, nil for NaN.
func known(x float64) *float64 {
	if math.IsNaN(x) {
		return nil
	}

	return &x
}

// obsSpans is every observable run of a result, in time order, from its
// per-minute observability (main's exposures keeps it for -json).
func obsSpans(s *scoring.Sky, obs []bool) []span {
	out := []span{}
	for i, ok := range obs {
		if !ok {
			continue
		}
		to := s.End
		if i+1 < len(s.Grid) {
			to = s.Grid[i+1]
		}
		if i > 0 && obs[i-1] {
			out[len(out)-1].To = to
		} else {
			out = append(out, span{s.Grid[i], to})
		}
	}

	return out
}

// eclipseJSON is the window's lunar eclipse, nil without one.
func eclipseJSON(s *scoring.Sky) *eclipse {
	var e eclipse
	for i, field := range []**span{&e.Penumbral, &e.Umbral, &e.Total} {
		if sp, ok := eclipseSpan(s, eclipsePhases[i].phase); ok {
			*field = &sp
		}
	}
	if e.Penumbral == nil {
		return nil
	}

	return &e
}

// moonUp lists the spans within the window during which the Moon is up, its
// upper limb on the refracted horizon as the header's rises and sets
// (astro.MoonHorizon).
func moonUp(s *scoring.Sky) []span {
	spans := []span{}
	for i, alt := range s.MoonAlt {
		switch up := alt > astro.MoonHorizon; {
		case up && (i == 0 || s.MoonAlt[i-1] <= astro.MoonHorizon):
			spans = append(spans, span{From: s.Grid[i], To: s.End})
		case !up && i > 0 && s.MoonAlt[i-1] > astro.MoonHorizon:
			spans[len(spans)-1].To = s.Grid[i]
		}
	}

	return spans
}

// modelClouds adds hour t's weather.Models cloud, by model key, and whether
// one disagrees with the scored forecast, when they were fetched.
func modelClouds(hour map[string]any, s *scoring.Sky, t time.Time) {
	m, ok := s.Models[t.Unix()]
	if !ok {
		return
	}
	models := map[string]float64{}
	for i, c := range m {
		if !math.IsNaN(c) {
			models[weather.Models[i].Key] = c // unrounded, as cloud
		}
	}
	hour["models"], hour["modelsDisagree"] = models, s.Disagrees(t)
}

// gustRain adds the hour's gust as scored, the forecast's too past its cap,
// and its rain when known.
func gustRain(hour map[string]any, h weather.HourWeather) {
	g := scoring.Gust(h.Gust, h.Wind)
	hour["gust"] = g
	if g < h.Gust {
		hour["gustForecast"] = h.Gust
	}
	if h.Precip >= 0 { // not NaN
		hour["precipitation"] = h.Precip
	}
}
