package observation

import v1 "github.com/omniviewdev/systems-broker/api/v1"

type pressure struct {
	Some *pressureLine `json:"some,omitempty"`
	Full *pressureLine `json:"full,omitempty"`
}

type pressureLine struct {
	Avg10   float64 `json:"avg10"`
	Avg60   float64 `json:"avg60"`
	Avg300  float64 `json:"avg300"`
	TotalUs uint64  `json:"totalUs"`
}

func projectPressure(input *v1.Pressure) *pressure {
	some, full := projectPressureLine(input.GetSome()), projectPressureLine(input.GetFull())
	if some == nil && full == nil {
		return nil
	}
	return &pressure{Some: some, Full: full}
}

func projectPressureLine(input *v1.PressureLine) *pressureLine {
	if input == nil || input.GetTotalUs() > maxSafeInt {
		return nil
	}
	for _, value := range [...]float64{input.GetAvg10(), input.GetAvg60(), input.GetAvg300()} {
		if !(value >= 0 && value <= 100) {
			return nil
		}
	}
	return &pressureLine{
		Avg10:   input.GetAvg10(),
		Avg60:   input.GetAvg60(),
		Avg300:  input.GetAvg300(),
		TotalUs: input.GetTotalUs(),
	}
}
