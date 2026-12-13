package internal

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/fans"
	"github.com/markusressel/fan2go/internal/hwmon"
	"github.com/markusressel/fan2go/internal/registry"
	"github.com/markusressel/fan2go/internal/sensors"
	"github.com/markusressel/fan2go/internal/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// switchableHwmonChips replaces getHwmonChips with chips that can be changed while a watcher scans them
type switchableHwmonChips struct {
	mu    sync.Mutex
	chips []*hwmon.HwMonController
	scans int
}

func useSwitchableHwmonChips(t *testing.T) *switchableHwmonChips {
	s := &switchableHwmonChips{}
	previous := getHwmonChips
	getHwmonChips = func() []*hwmon.HwMonController {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.scans++
		return s.chips
	}
	t.Cleanup(func() { getHwmonChips = previous })
	return s
}

func (s *switchableHwmonChips) set(chips ...*hwmon.HwMonController) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.chips = chips
}

func (s *switchableHwmonChips) scanCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.scans
}

func amdgpuChip() *hwmon.HwMonController {
	return &hwmon.HwMonController{
		Platform: "amdgpu-pci-0300",
		Sensors: map[int]*sensors.HwmonSensor{
			2: {Label: "junction", Index: 2, Channel: 2, Input: "/sys/class/hwmon/hwmon15/temp2_input"},
		},
		Fans: []*fans.HwMonFan{{Config: configuration.FanConfig{HwMon: &configuration.HwMonFanConfig{
			Index: 1, RpmChannel: 1, PwmChannel: 1, SysfsPath: "/sys/class/hwmon/hwmon15",
		}}}},
	}
}

func gpuSensorConfig() configuration.SensorConfig {
	return configuration.SensorConfig{ID: "gpu", HwMon: &configuration.HwMonSensorConfig{Platform: "amdgpu", Channel: 2}}
}

func gpuFanConfig() configuration.FanConfig {
	return configuration.FanConfig{ID: "gpu_fan", HwMon: &configuration.HwMonFanConfig{Platform: "amdgpu", RpmChannel: 1}}
}

type watcherRun struct {
	reloadChan chan struct{}
	done       chan struct{}
	cancel     context.CancelFunc
}

func startWatcher(reg *registry.Registry, clock util.Clock) watcherRun {
	ctx, cancel := context.WithCancel(context.Background())
	run := watcherRun{reloadChan: make(chan struct{}, 1), done: make(chan struct{}), cancel: cancel}
	go func() {
		defer close(run.done)
		watchMissingHwmonDevices(ctx, reg, run.reloadChan, clock)
	}()
	return run
}

func waitDone(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the watcher didn't return")
	}
}

// A sensor whose hwmon device isn't found is created without an input and recorded as missing, without changing its
// config.
func TestInitializeSensors_SensorNotFound_IsCreatedUnresolvedAndRecordedAsMissing(t *testing.T) {
	setUpSensorFailureTestConfig(t)
	reg := registry.NewRegistry()
	config := gpuSensorConfig()

	// WHEN
	require.NoError(t, initializeSensors(nil, reg, []configuration.SensorConfig{config}))

	// THEN
	sensor, ok := reg.GetSensor("gpu")
	require.True(t, ok)
	assert.False(t, sensor.(*sensors.HwmonSensor).IsResolved())
	_, err := sensor.GetValue()
	assert.ErrorIs(t, err, sensors.ErrHwmonDeviceNotFound)
	missing := reg.MissingHwmonSensors()
	require.Len(t, missing, 1)
	assert.Equal(t, "gpu", missing[0].ID)
	assert.NotSame(t, config.HwMon, missing[0].HwMon)
}

// A fan whose hwmon device isn't found is recorded as missing.
func TestInitializeFans_FanNotFound_IsRecordedAsMissing(t *testing.T) {
	reg := registry.NewRegistry()

	// WHEN
	_, err := initializeFans(nil, reg, []configuration.FanConfig{gpuFanConfig()})

	// THEN
	require.NoError(t, err)
	_, ok := reg.GetFan("gpu_fan")
	assert.False(t, ok)
	missing := reg.MissingHwmonFans()
	require.Len(t, missing, 1)
	assert.Equal(t, "gpu_fan", missing[0].ID)
}

// The watcher returns right away if nothing is missing, without scanning.
func TestWatchMissingHwmonDevices_NothingMissing_ReturnsWithoutScanning(t *testing.T) {
	chips := useSwitchableHwmonChips(t)
	run := startWatcher(registry.NewRegistry(), util.NewFakeClock(time.Unix(0, 0)))
	defer run.cancel()

	waitDone(t, run.done)
	assert.Equal(t, 0, chips.scanCount())
	assert.Empty(t, run.reloadChan)
}

// registerUnresolvedGpuSensor registers the gpu sensor like initializeSensors does if its device isn't found
func registerUnresolvedGpuSensor(t *testing.T, reg *registry.Registry) *sensors.HwmonSensor {
	sensor, err := sensors.NewSensor(gpuSensorConfig())
	require.NoError(t, err)
	reg.RegisterSensor(sensor)
	reg.AddMissingHwmonSensor(gpuSensorConfig())
	return sensor.(*sensors.HwmonSensor)
}

// The device of a missing sensor appears late (e.g. amdgpu during boot): the watcher resolves the sensor in place
// once it's there, without a reload, and backs off while it isn't.
func TestWatchMissingHwmonDevices_SensorAppears_ResolvesItWithoutReload(t *testing.T) {
	chips := useSwitchableHwmonChips(t)
	clock := util.NewFakeClock(time.Unix(0, 0))
	reg := registry.NewRegistry()
	sensor := registerUnresolvedGpuSensor(t, reg)
	run := startWatcher(reg, clock)
	defer run.cancel()

	// first scan: still missing
	clock.BlockUntil(1)
	clock.Advance(missingHwmonFirstCheckDelay)
	clock.BlockUntil(1)
	assert.Equal(t, 1, chips.scanCount())
	assert.Empty(t, run.reloadChan)

	// the interval doubled: no scan after the first delay
	chips.set(amdgpuChip())
	clock.Advance(missingHwmonFirstCheckDelay)
	assert.Equal(t, 1, chips.scanCount())

	// WHEN the doubled interval has passed
	clock.Advance(missingHwmonFirstCheckDelay)

	// THEN: nothing is missing anymore, so the watcher returns
	waitDone(t, run.done)
	assert.Equal(t, 2, chips.scanCount())
	assert.Empty(t, run.reloadChan)
	assert.True(t, sensor.IsResolved())
	assert.Equal(t, "/sys/class/hwmon/hwmon15/temp2_input", sensor.Input)
	assert.Equal(t, "junction", sensor.GetLabel())
	// the recorded config isn't changed by the lookups
	assert.Empty(t, reg.MissingHwmonSensors()[0].HwMon.TempInput)
}

// A sensor appears while a fan is still missing: the sensor is resolved, and the watcher keeps waiting for the fan.
func TestWatchMissingHwmonDevices_SensorAppearsFanStillMissing_KeepsWatching(t *testing.T) {
	chips := useSwitchableHwmonChips(t)
	chips.set(&hwmon.HwMonController{Platform: "amdgpu-pci-0300", Sensors: amdgpuChip().Sensors})
	clock := util.NewFakeClock(time.Unix(0, 0))
	reg := registry.NewRegistry()
	sensor := registerUnresolvedGpuSensor(t, reg)
	reg.AddMissingHwmonFan(gpuFanConfig())
	run := startWatcher(reg, clock)
	defer run.cancel()

	// WHEN
	clock.BlockUntil(1)
	clock.Advance(missingHwmonFirstCheckDelay)

	// THEN
	clock.BlockUntil(1)
	assert.True(t, sensor.IsResolved())
	assert.Empty(t, run.reloadChan)

	// the fan appears
	chips.set(amdgpuChip())
	clock.Advance(2 * missingHwmonFirstCheckDelay)
	waitDone(t, run.done)
	assert.Len(t, run.reloadChan, 1)
}

// The device of a missing fan appears: the watcher requests a reload.
func TestWatchMissingHwmonDevices_FanAppears_RequestsReload(t *testing.T) {
	chips := useSwitchableHwmonChips(t)
	chips.set(amdgpuChip())
	clock := util.NewFakeClock(time.Unix(0, 0))
	reg := registry.NewRegistry()
	reg.AddMissingHwmonFan(gpuFanConfig())
	run := startWatcher(reg, clock)
	defer run.cancel()

	// WHEN
	clock.BlockUntil(1)
	clock.Advance(missingHwmonFirstCheckDelay)

	// THEN
	waitDone(t, run.done)
	assert.Len(t, run.reloadChan, 1)
}

// A reload is already requested: the watcher doesn't block on the full channel.
func TestWatchMissingHwmonDevices_ReloadAlreadyRequested_DoesNotBlock(t *testing.T) {
	chips := useSwitchableHwmonChips(t)
	chips.set(amdgpuChip())
	clock := util.NewFakeClock(time.Unix(0, 0))
	reg := registry.NewRegistry()
	reg.AddMissingHwmonFan(gpuFanConfig())
	run := startWatcher(reg, clock)
	defer run.cancel()
	run.reloadChan <- struct{}{}

	// WHEN
	clock.BlockUntil(1)
	clock.Advance(missingHwmonFirstCheckDelay)

	// THEN
	waitDone(t, run.done)
	assert.Len(t, run.reloadChan, 1)
}

// The interval between scans grows up to missingHwmonMaxCheckInterval while the device stays missing.
func TestWatchMissingHwmonDevices_StaysMissing_IntervalIsCapped(t *testing.T) {
	chips := useSwitchableHwmonChips(t)
	clock := util.NewFakeClock(time.Unix(0, 0))
	reg := registry.NewRegistry()
	registerUnresolvedGpuSensor(t, reg)
	run := startWatcher(reg, clock)

	interval := missingHwmonFirstCheckDelay
	for i := 1; i <= 10; i++ {
		clock.BlockUntil(1)
		clock.Advance(interval)
		clock.BlockUntil(1)
		require.Equal(t, i, chips.scanCount())
		interval = min(2*interval, missingHwmonMaxCheckInterval)
	}
	assert.Equal(t, missingHwmonMaxCheckInterval, interval)
	clock.Advance(missingHwmonMaxCheckInterval - time.Nanosecond)
	assert.Equal(t, 10, chips.scanCount())

	// WHEN the daemon stops
	run.cancel()

	// THEN
	waitDone(t, run.done)
	assert.Empty(t, run.reloadChan)
}

// startWatcherWithoutReloads starts watchMissingHwmonDevices without a reload channel, as after a failed reload
func startWatcherWithoutReloads(reg *registry.Registry, clock util.Clock) watcherRun {
	ctx, cancel := context.WithCancel(context.Background())
	run := watcherRun{done: make(chan struct{}), cancel: cancel}
	go func() {
		defer close(run.done)
		watchMissingHwmonDevices(ctx, reg, nil, clock)
	}()
	return run
}

// Without a reload channel, the fans aren't watched: with only missing fans, the watcher returns without scanning.
func TestWatchMissingHwmonDevices_NoReloadChannel_OnlyFansMissing_ReturnsWithoutScanning(t *testing.T) {
	chips := useSwitchableHwmonChips(t)
	chips.set(amdgpuChip())
	reg := registry.NewRegistry()
	reg.AddMissingHwmonFan(gpuFanConfig())

	// WHEN
	run := startWatcherWithoutReloads(reg, util.NewFakeClock(time.Unix(0, 0)))
	defer run.cancel()

	// THEN
	waitDone(t, run.done)
	assert.Equal(t, 0, chips.scanCount())
}

// Without a reload channel, the watcher still resolves the missing sensors, and the device of a missing fan that
// appears changes nothing.
func TestWatchMissingHwmonDevices_NoReloadChannel_FanAppears_KeepsWatchingTheSensor(t *testing.T) {
	chips := useSwitchableHwmonChips(t)
	chip := amdgpuChip()
	chip.Sensors = nil
	chips.set(chip)
	clock := util.NewFakeClock(time.Unix(0, 0))
	reg := registry.NewRegistry()
	sensor := registerUnresolvedGpuSensor(t, reg)
	reg.AddMissingHwmonFan(gpuFanConfig())
	run := startWatcherWithoutReloads(reg, clock)
	defer run.cancel()

	// WHEN: the device of the fan is there, the one of the sensor isn't
	blockUntil(t, clock, 1)
	clock.Advance(missingHwmonFirstCheckDelay)

	// THEN: the watcher waits for the next scan
	blockUntil(t, clock, 1)
	assert.Equal(t, 1, chips.scanCount())
	assert.False(t, sensor.IsResolved())

	// WHEN: the device of the sensor appears
	chips.set(amdgpuChip())
	clock.Advance(2 * missingHwmonFirstCheckDelay)

	// THEN: the sensor is resolved, and nothing is missing anymore
	waitDone(t, run.done)
	assert.True(t, sensor.IsResolved())
	assert.Equal(t, 2, chips.scanCount())
}
