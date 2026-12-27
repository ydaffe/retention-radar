package server

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/ydaffe/retention-radar/internal/detect"
	"github.com/ydaffe/retention-radar/internal/event"
	"github.com/ydaffe/retention-radar/internal/state"
)

// Report is everything the dashboard shows.
type Report struct {
	Now     time.Time `json:"now"`
	Players int       `json:"players"`
	Series  []Series  `json:"series"`
	Alerts  []Alert   `json:"alerts"`
}

// Series is the retention of one platform for one window, by join day.
type Series struct {
	Platform string `json:"platform"`
	Window   int    `json:"window"`
	Days     []Day  `json:"days"`
}

// Day is one cohort. Expected and Low are missing while history is too short.
type Day struct {
	Date     string   `json:"date"`
	Joined   int      `json:"joined"`
	Returned int      `json:"returned"`
	Expected *float64 `json:"expected,omitempty"`
	Low      *float64 `json:"low,omitempty"`
	Drop     bool     `json:"drop,omitempty"`
}

// Alert is a drop in one series.
type Alert struct {
	Platform    string   `json:"platform"`
	Window      int      `json:"window"`
	First       string   `json:"first"`
	Last        string   `json:"last"`
	Ongoing     bool     `json:"ongoing"`
	Rate        float64  `json:"rate"`
	Expected    float64  `json:"expected"`
	Lost        int      `json:"lost"`
	NewVersions []string `json:"new_versions,omitempty"`
	Text        string   `json:"text"`
}

func date(day int32) string { return event.DayTime(day).Format(time.DateOnly) }

// Build computes the report as of now.
func Build(s *state.State, now time.Time) Report {
	rep := Report{Now: now, Players: s.Players(), Series: []Series{}, Alerts: []Alert{}}
	cohorts := s.Cohorts()
	platforms := make([]string, 0, len(cohorts))
	for p := range cohorts {
		platforms = append(platforms, p)
	}
	sort.Strings(platforms) // "all" sorts first

	for _, platform := range platforms {
		cfg := detect.Strict
		if platform == "all" {
			cfg = detect.Default
		}
		for i, window := range state.Windows {
			var points []detect.Point
			for _, c := range cohorts[platform] {
				if state.Complete(c.Day, window, now) {
					points = append(points, detect.Point{Day: c.Day, N: c.Size, K: c.Returned[i]})
				}
			}
			results := detect.Run(points, cfg)
			series := Series{Platform: platform, Window: window, Days: []Day{}}
			for _, r := range results {
				d := Day{Date: date(r.Day), Joined: r.N, Returned: r.K, Drop: r.Drop}
				if r.Judged {
					d.Expected, d.Low = &r.Expected, &r.Low
				}
				series.Days = append(series.Days, d)
			}
			rep.Series = append(rep.Series, series)
			for _, in := range detect.Incidents(results) {
				rep.Alerts = append(rep.Alerts, alert(s, platform, window, in, points[len(points)-1].Day))
			}
		}
	}
	sort.SliceStable(rep.Alerts, func(i, j int) bool { return rep.Alerts[i].First > rep.Alerts[j].First })
	return rep
}

func alert(s *state.State, platform string, window int, in detect.Incident, latest int32) Alert {
	a := Alert{
		Platform: platform, Window: window, First: date(in.First), Last: date(in.Last),
		Ongoing: in.Last >= latest-1, Rate: in.Rate, Expected: in.Expect, Lost: in.Lost,
	}
	// A sustained drop is noticed up to two days after it starts, and players
	// who joined the day before an update may meet it on their first return.
	for day := in.First - 2; day <= in.First+int32(window); day++ {
		a.NewVersions = append(a.NewVersions, s.NewVersions(day)...)
	}
	who := "players"
	if platform != "all" {
		who = platform + " players"
	}
	a.Text = fmt.Sprintf("Day-%d retention of %s who joined from %s to %s was %.1f%%, and %.1f%% was expected. About %d fewer came back.",
		window, who, a.First, a.Last, 100*a.Rate, 100*a.Expected, a.Lost)
	if len(a.NewVersions) > 0 && len(a.NewVersions) <= 5 {
		a.Text += " Game versions first seen around then: " + strings.Join(a.NewVersions, ", ") + "."
	}
	return a
}
