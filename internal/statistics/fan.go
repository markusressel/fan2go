package statistics

import (
	"github.com/markusressel/fan2go/internal/controller"
	"github.com/markusressel/fan2go/internal/fans"
	"github.com/prometheus/client_golang/prometheus"
)

const fanSubsystem = "fan"

// fanCollectorEntry is a fan together with the controller that controls it
type fanCollectorEntry struct {
	fan        fans.Fan
	controller controller.FanController
}

// FanCollector exports the values of the fans as fan2go maintains them, with the names and meanings of the fields
// of the APIs (pwm, targetPwm, rpm, rpmMovingAvg): the last readings of the fan and the target PWM value of its
// controller. It doesn't access the fan hardware, so a scrape doesn't trigger any hardware reads. A value the fan
// doesn't have (null in the APIs) isn't exported.
type FanCollector struct {
	fans         []fanCollectorEntry
	pwm          *prometheus.Desc
	targetPwm    *prometheus.Desc
	rpm          *prometheus.Desc
	rpmMovingAvg *prometheus.Desc
}

func NewFanCollector(fanControllers map[fans.Fan]controller.FanController) *FanCollector {
	var entries []fanCollectorEntry
	for fan, fanController := range fanControllers {
		entries = append(entries, fanCollectorEntry{fan: fan, controller: fanController})
	}
	return &FanCollector{
		fans: entries,
		pwm: prometheus.NewDesc(prometheus.BuildFQName(namespace, fanSubsystem, "pwm"),
			"PWM value the fan reported when it was read last (raw value, after the pwmMap), not exported if the fan can't report it",
			[]string{"id"}, nil,
		),
		targetPwm: prometheus.NewDesc(prometheus.BuildFQName(namespace, fanSubsystem, "target_pwm"),
			"PWM value fan2go last chose for the fan (target value, before the pwmMap, like minPwm and maxPwm), not exported while fan2go doesn't control the fan",
			[]string{"id"}, nil,
		),
		rpm: prometheus.NewDesc(prometheus.BuildFQName(namespace, fanSubsystem, "rpm"),
			"RPM value the fan reported when it was read last, not exported if the fan has no RPM sensor",
			[]string{"id"}, nil,
		),
		rpmMovingAvg: prometheus.NewDesc(prometheus.BuildFQName(namespace, fanSubsystem, "rpm_moving_avg"),
			"Moving average of the RPM value of the fan (rpmRollingWindowSize), which fan2go uses, not exported if the fan has no RPM sensor",
			[]string{"id"}, nil,
		),
	}
}

func (collector *FanCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- collector.pwm
	ch <- collector.targetPwm
	ch <- collector.rpm
	ch <- collector.rpmMovingAvg
}

// Collect implements required collect function for all prometheus collectors
func (collector *FanCollector) Collect(ch chan<- prometheus.Metric) {
	for _, entry := range collector.fans {
		fanId := entry.fan.GetId()
		readings := fans.LastReadingsOf(entry.fan)
		if readings.Pwm != nil {
			ch <- prometheus.MustNewConstMetric(collector.pwm, prometheus.GaugeValue, float64(*readings.Pwm), fanId)
		}
		if target, ok := entry.controller.GetTargetPwm(); ok {
			ch <- prometheus.MustNewConstMetric(collector.targetPwm, prometheus.GaugeValue, float64(target), fanId)
		}
		if readings.Rpm != nil {
			ch <- prometheus.MustNewConstMetric(collector.rpm, prometheus.GaugeValue, float64(*readings.Rpm), fanId)
		}
		if readings.RpmMovingAvg != nil {
			ch <- prometheus.MustNewConstMetric(collector.rpmMovingAvg, prometheus.GaugeValue, *readings.RpmMovingAvg, fanId)
		}
	}
}
