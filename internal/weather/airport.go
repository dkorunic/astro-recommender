// SPDX-FileCopyrightText: 2026 Dinko Korunic <dinko.korunic@gmail.com>
// SPDX-License-Identifier: MIT

package weather

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/dkorunic/astro-recommender/internal/fetch"
	"github.com/dkorunic/astro-recommender/internal/num"
	"github.com/dkorunic/astro-recommender/internal/sanitize"
)

var errAirport = errors.New("aviation weather")

const (
	// AirportRange is the farthest airport whose report stands for the site, km.
	AirportRange = 20.0
	// AirportMaxAge is the oldest report shown: METARs come every 30 or 60 min.
	AirportMaxAge = 90 * time.Minute
	// AirportHold is how long a report of low cloud or fog is taken to hold:
	// at Zagreb over two winters it was still reported 6 h later in 85% of
	// cases, 93% for fog (MODELS.md).
	AirportHold = 6 * time.Hour
	// lowBase is the cloud base below which broken or overcast cloud counts,
	// hundreds of feet: CAVOK and NSC say nothing above 5000 ft.
	lowBase = 50
	// fogVis is the visibility under which the report counts as fog, statute miles (1 km).
	fogVis = 0.62
)

// Airport is the nearest airport's latest METAR within AirportRange: whether
// it reports low cloud or fog now. Display only; a METAR sees no cloud above
// 5000 ft, so Low false is not a clear sky.
type Airport struct {
	Time    time.Time
	Station string // ICAO
	Name    string
	Raw     string
	Reason  string  // the groups that make it Low: "FG VV001", "OVC003", "visibility 600 m"
	KM      float64 // from the site
	Low     bool    // broken or overcast cloud below 5000 ft, sky obscured, or fog
}

// metarURL is the Aviation Weather Center's data API; it sends no CORS
// headers, so the browser build goes through the Worker's /metar route,
// which takes the same query. Variables, so tests can use a local server.
var (
	metarURL = "https://aviationweather.gov/api/data/metar"
	metarJS  = "https://proxy.astrorecommender.org/metar"
)

// NearestAirport returns the nearest airport within AirportRange whose
// latest METAR is at most AirportMaxAge old at now; nil without one.
func NearestAirport(ctx context.Context, lat, lon float64, now time.Time) (*Airport, error) {
	dlat := AirportRange / 111.2
	// ponytail: no box across the antimeridian or a pole; a site there gets none.
	dlon := min(180, dlat/math.Max(math.Cos(lat*math.Pi/180), 0.01))
	base := metarURL
	if runtime.GOOS == "js" {
		base = metarJS
	}
	url := fmt.Sprintf("%s?bbox=%.2f,%.2f,%.2f,%.2f&format=json", base,
		max(-90, lat-dlat), max(-180, lon-dlon), min(90, lat+dlat), min(180, lon+dlon))
	var body []struct {
		ICAO  string          `json:"icaoId"`
		Name  string          `json:"name"`
		Raw   string          `json:"rawOb"`
		Visib json.RawMessage `json:"visib"`
		Obs   int64           `json:"obsTime"`
		Lat   float64         `json:"lat"`
		Lon   float64         `json:"lon"`
	}
	// No station in the box is 204 No Content, no body: an empty list.
	if err := fetch.GetJSON(ctx, url, &body); err != nil {
		if se, ok := errors.AsType[*fetch.StatusError](err); !ok || se.Code != http.StatusNoContent {
			return nil, fmt.Errorf("%w: %w", errAirport, err)
		}
	}
	var best *Airport
	for _, m := range body {
		t := time.Unix(m.Obs, 0)
		if !num.Finite(m.Lat) || !num.Finite(m.Lon) || now.Sub(t) > AirportMaxAge || t.Sub(now) > 10*time.Minute {
			continue
		}
		km := distanceKM(lat, lon, m.Lat, m.Lon)
		if km > AirportRange || (best != nil && km >= best.KM) {
			continue
		}
		raw := sanitize.Text(m.Raw)
		reason := LowReason(raw, visib(m.Visib))
		best = &Airport{
			Time: t, Station: sanitize.Text(m.ICAO), Name: sanitize.Text(m.Name), Raw: raw,
			Reason: reason, KM: km, Low: reason != "",
		}
	}

	return best, nil
}

// visib reads the API's visibility, statute miles: a number or "10+"; NaN
// when absent.
func visib(raw json.RawMessage) float64 {
	s := strings.TrimSuffix(strings.Trim(string(raw), `"`), "+")
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || !num.Finite(v) || v < 0 {
		return math.NaN()
	}

	return v
}

var (
	lowCloud = regexp.MustCompile(`^(BKN|OVC)(\d{3})`)
	vertical = regexp.MustCompile(`^VV(\d{3}|///)$`)
	fog      = regexp.MustCompile(`^(FZ)?FG$`) // not MIFG, BCFG, PRFG or VCFG: the sky stays visible
)

// LowReason returns the groups of the METAR's present weather that mean low
// cloud or fog (broken or overcast below 5000 ft, a vertical visibility, fog,
// visibility under 1 km, vis in statute miles, NaN unknown), space-separated;
// "" when none. Trend and remark groups, a forecast, are left out.
func LowReason(raw string, vis float64) string {
	var why []string
	for g := range strings.FieldsSeq(raw) {
		if g == "TEMPO" || g == "BECMG" || g == "NOSIG" || g == "RMK" || strings.HasPrefix(g, "PROB") {
			break
		}
		if m := lowCloud.FindStringSubmatch(g); m != nil {
			if base, _ := strconv.Atoi(m[2]); base < lowBase {
				why = append(why, g)
			}
		} else if vertical.MatchString(g) || fog.MatchString(g) {
			why = append(why, g)
		}
	}
	if vis < fogVis {
		why = append(why, fmt.Sprintf("visibility %.0f m", vis*1609.344))
	}

	return strings.Join(why, " ")
}

// distanceKM is the great-circle distance between two points, km.
func distanceKM(lat1, lon1, lat2, lon2 float64) float64 {
	const r = 6371.0
	p1, p2 := lat1*math.Pi/180, lat2*math.Pi/180
	dp, dl := p2-p1, (lon2-lon1)*math.Pi/180
	a := math.Sin(dp/2)*math.Sin(dp/2) + math.Cos(p1)*math.Cos(p2)*math.Sin(dl/2)*math.Sin(dl/2)

	return 2 * r * math.Asin(math.Min(1, math.Sqrt(a)))
}
