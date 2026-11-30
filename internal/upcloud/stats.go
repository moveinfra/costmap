package upcloud

import (
	"strconv"
	"strings"
)

// The server statistics API returns formatted strings such as "0 %", "8.6 hours" and "1.2 GiB". The parsers below
// accept the units seen in real answers and a few obvious relatives, and report ok=false for everything else, so an
// unknown format gives "not measured" instead of a wrong number.

// splitStat splits "8.6 hours" into 8.6 and "hours".
func splitStat(s string) (value float64, unit string, ok bool) {
	s = strings.TrimSpace(s)
	end := 0
	for end < len(s) && (s[end] >= '0' && s[end] <= '9' || s[end] == '.') {
		end++
	}
	if end == 0 {
		return 0, "", false
	}
	v, err := strconv.ParseFloat(s[:end], 64)
	if err != nil {
		return 0, "", false
	}
	unit = strings.TrimSpace(s[end:])
	if strings.ContainsAny(unit, "0123456789., ") {
		return 0, "", false // "1,234 GiB", "1 234 B", "1e9 B": not a format we know
	}
	return v, unit, true
}

// statPercent parses "37 %".
func statPercent(s string) (float64, bool) {
	v, unit, ok := splitStat(s)
	if !ok || unit != "%" {
		return 0, false
	}
	return v, true
}

// statBytes parses a byte count such as "1.2 GiB" or "512 B".
func statBytes(s string) (float64, bool) {
	v, unit, ok := splitStat(s)
	if !ok {
		return 0, false
	}
	factors := map[string]float64{
		"B": 1, "KiB": 1 << 10, "MiB": 1 << 20, "GiB": 1 << 30, "TiB": 1 << 40, "PiB": 1 << 50,
		"kB": 1e3, "KB": 1e3, "MB": 1e6, "GB": 1e9, "TB": 1e12, "PB": 1e15,
	}
	f, ok := factors[unit]
	if !ok {
		return 0, false
	}
	return v * f, true
}

// statHours parses a duration such as "8.6 hours" or "16 minutes" into hours.
func statHours(s string) (float64, bool) {
	v, unit, ok := splitStat(s)
	if !ok {
		return 0, false
	}
	switch strings.TrimSuffix(unit, "s") {
	case "second":
		return v / 3600, true
	case "minute":
		return v / 60, true
	case "hour":
		return v, true
	case "day":
		return v * 24, true
	}
	return 0, false
}

// statVariable is one series summary of a statistics answer.
type statVariable struct {
	Title   string `json:"title"`
	Average string `json:"average"`
	Maximum string `json:"maximum"`
	Total   string `json:"total"`
}

// statAnswer is the answer of GET /1.3/server/{uuid}/stats/.../monthly.
type statAnswer struct {
	Stats struct {
		Monthly struct {
			Summary struct {
				Variable []statVariable `json:"variable"`
			} `json:"summary"`
		} `json:"monthly"`
	} `json:"stats"`
}

// variable returns the series with the given title.
func (a *statAnswer) variable(title string) (statVariable, bool) {
	for _, v := range a.Stats.Monthly.Summary.Variable {
		if v.Title == title {
			return v, true
		}
	}
	return statVariable{}, false
}
