//go:build !disable_nvml

package fans

import (
	"testing"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/stretchr/testify/assert"
)

func TestNvidiaFan_GetMinPwm_WithoutCurveData(t *testing.T) {
	for _, tt := range minPwmWithoutCurveDataTests {
		t.Run(tt.name, func(t *testing.T) {
			config := configuration.FanConfig{ID: "nvidia", Nvidia: &configuration.NvidiaFanConfig{},
				MinPwm: tt.minPwm, StartPwm: tt.startPwm}
			fan := &NvidiaFan{MinPwm: config.MinPwm, StartPwm: config.StartPwm, Config: config}
			if tt.derivedMinPwm != nil {
				fan.SetMinPwm(*tt.derivedMinPwm, false)
			}
			assert.Equal(t, tt.wantMin, fan.GetMinPwm())
		})
	}
}
