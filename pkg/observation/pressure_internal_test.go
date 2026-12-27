package observation

import (
	"encoding/json"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func TestCPUPressureFramePresence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		os      string
		present bool
	}{
		{"linux", true},
		{"darwin", false},
	} {
		t.Run(tc.os, func(t *testing.T) {
			t.Parallel()
			var s hostSampler
			cut := hostMetricsCut(1)
			host := cut.GetRecords()[0].GetHost()
			host.Os = tc.os
			host.CpuPressure = &v1.Pressure{Some: &v1.PressureLine{}, Full: &v1.PressureLine{Avg10: 47}}
			f, err := s.project("instance", cut, 1000)
			if err != nil {
				t.Fatal(err)
			}
			data, err := json.Marshal(f.Host)
			if err != nil {
				t.Fatal(err)
			}
			var decoded map[string]json.RawMessage
			if unmarshalErr := json.Unmarshal(data, &decoded); unmarshalErr != nil {
				t.Fatal(unmarshalErr)
			}
			value, present := decoded["cpuPressure"]
			if present != tc.present ||
				present && string(value) != `{"some":{"avg10":0,"avg60":0,"avg300":0,"totalUs":0}}` {
				t.Fatalf("wrong host pressure presence or shape: %s", data)
			}

			next := hostMetricsCut(2)
			next.GetRecords()[0].GetHost().Os = tc.os
			recovered, err := s.project("instance", next, 1000)
			if err != nil || recovered.Host.CPUPressure != nil {
				t.Fatalf("missing PSI cut inherited previous pressure: %+v, %v", recovered.Host.CPUPressure, err)
			}
		})
	}
}
