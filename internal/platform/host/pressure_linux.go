//go:build linux

package host

import (
	"strconv"
	"strings"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

// pressureLineFields counts the kind and avg10, avg60, avg300 and total tokens of a PSI line.
const pressureLineFields = 4

func readPressure(path string, readFull bool) *v1.Pressure {
	raw, err := readSmall(path)
	if err != nil {
		// PSI can be disabled or absent on older kernels. Do not infer it.
		return nil
	}
	return parsePressure(raw, readFull)
}

func parsePressure(raw string, readFull bool) *v1.Pressure {
	var some, full *v1.PressureLine
	var seenSome, seenFull bool
	for line := range strings.SplitSeq(raw, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		switch fields[0] {
		case "some":
			if seenSome {
				return nil
			}
			seenSome = true
			some = parsePressureLine(fields[1:])
		case "full":
			// System-level CPU full is undefined; newer kernels report zero
			// for compatibility. Never present that as a measurement.
			if readFull {
				if seenFull {
					return nil
				}
				seenFull = true
				full = parsePressureLine(fields[1:])
			}
		}
	}
	if some == nil && full == nil {
		return nil
	}
	return &v1.Pressure{Some: some, Full: full}
}

func parsePressureLine(fields []string) *v1.PressureLine {
	if len(fields) < pressureLineFields {
		return nil
	}
	var averages [3]float64
	for i, prefix := range [...]string{"avg10=", "avg60=", "avg300="} {
		raw, ok := strings.CutPrefix(fields[i], prefix)
		v, err := strconv.ParseFloat(raw, 64)
		if !ok || err != nil || !(v >= 0 && v <= 100) {
			return nil
		}
		averages[i] = v
	}
	raw, ok := strings.CutPrefix(fields[3], "total=")
	total, err := strconv.ParseUint(raw, 10, 64)
	if !ok || err != nil {
		return nil
	}
	return &v1.PressureLine{Avg10: averages[0], Avg60: averages[1], Avg300: averages[2], TotalUs: total}
}
