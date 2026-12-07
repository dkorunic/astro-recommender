// SPDX-FileCopyrightText: 2026 Dinko Korunic <dinko.korunic@gmail.com>
// SPDX-License-Identifier: MIT

package weather

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestLowReason(t *testing.T) {
	nan := math.NaN()
	for _, tc := range []struct {
		raw  string
		vis  float64
		want string
	}{
		{"LDZA 101700Z 10003KT 0100 R04/0325N FG VV001 00/M01 Q1004 BECMG FZFG", 0.06, "FG VV001 visibility 97 m"},
		{"METAR LDZA 040930Z VRB02KT 2000 BR OVC003 M04/M04 Q1041 TEMPO -FZDZ", 1.24, "OVC003"},
		{"LDZA 120000Z 23003KT CAVOK M10/M12 Q1023 NOSIG", 6.21, ""},
		{"LDZA 150100Z 25003KT 9999 R22/1200D MIFG NSC 02/00 Q1021 NOSIG", 6.21, ""},  // shallow fog: sky visible
		{"LDZA 151000Z 25003KT 9999 BKN060 OVC080 02/00 Q1021 TEMPO BKN010", nan, ""}, // high base; the trend is a forecast
		{"KJFK 040951Z 31008KT 10SM BKN045CB 04/M03 A3021 RMK OVC010", 10, "BKN045CB"},
		{"EGLL 040950Z 00000KT 0300 FZFG VV/// M02/M02 Q1030", nan, "FZFG VV///"},
		{"EDDM 040950Z 27005KT 9999 SCT004 FEW020 03/01 Q1018", nan, ""}, // scattered: sky mostly visible
	} {
		if got := LowReason(tc.raw, tc.vis); got != tc.want {
			t.Errorf("LowReason(%q, %g) = %q, want %q", tc.raw, tc.vis, got, tc.want)
		}
	}
}

func TestNearestAirport(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	obs := now.Add(-30 * time.Minute).Unix()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("bbox") == "" || r.URL.Query().Get("format") != "json" {
			http.Error(w, "bad query", http.StatusBadRequest)

			return
		}
		// The API answers 204 No Content, no body, when no station is in the box.
		if r.URL.Query().Get("bbox") == "-0.18,-0.18,0.18,0.18" {
			w.WriteHeader(http.StatusNoContent)

			return
		}
		fmt.Fprintf(w, `[
 {"icaoId":"FAR1","obsTime":%d,"rawOb":"FAR1 040930Z CAVOK","lat":46.0,"lon":16.07,"name":"Far","visib":"10+"},
 {"icaoId":"OLD1","obsTime":%d,"rawOb":"OLD1 040730Z CAVOK","lat":45.83,"lon":16.07,"name":"Old","visib":"10+"},
 {"icaoId":"LDZA","obsTime":%d,"rawOb":"METAR LDZA 040930Z VRB02KT 2000 BR OVC003 M04/M04 Q1041","lat":45.729,"lon":16.054,"name":"Zagreb","visib":1.24},
 {"icaoId":"BAD1","obsTime":%d,"rawOb":"BAD1","lat":null,"lon":16.0,"name":"Bad"}
]`, obs, now.Add(-150*time.Minute).Unix(), obs, obs)
	}))
	defer srv.Close()
	oldURL, oldJS := metarURL, metarJS
	metarURL, metarJS = srv.URL, srv.URL
	defer func() { metarURL, metarJS = oldURL, oldJS }()

	a, err := NearestAirport(context.Background(), 45.83, 16.07, now)
	if err != nil {
		t.Fatal(err)
	}
	if a == nil || a.Station != "LDZA" || !a.Low || a.Reason != "OVC003" || a.KM < 10 || a.KM > 12 || a.Time.Unix() != obs {
		t.Fatalf("NearestAirport = %+v, want LDZA, low (OVC003), ~11 km", a)
	}
	// Nothing in range: no airport, no error.
	if a, err = NearestAirport(context.Background(), 40, 10, now); a != nil || err != nil {
		t.Fatalf("far site: %+v, %v, want nil, nil", a, err)
	}
	if a, err = NearestAirport(context.Background(), 0, 0, now); a != nil || err != nil {
		t.Fatalf("no station (204): %+v, %v, want nil, nil", a, err)
	}
}
