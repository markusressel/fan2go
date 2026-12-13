package internal

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/controller"
	"github.com/markusressel/fan2go/internal/curves"
	"github.com/markusressel/fan2go/internal/fans"
	"github.com/markusressel/fan2go/internal/persistence"
	"github.com/markusressel/fan2go/internal/registry"
	"github.com/markusressel/fan2go/internal/util"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// validTestConfig is a minimal valid config file (dbPath: valid.db)
const validTestConfig = `
dbPath: valid.db
sensors:
  - id: sensor
    file:
      path: /dev/null
curves:
  - id: curve
    linear:
      sensor: sensor
      steps:
        - 40: 0
        - 80: 255
fans:
  - id: fan
    curve: curve
    file:
      path: /dev/null
`

// invalidTestConfig is a config file that loads, but fails validation
// (adjustmentTickRate 0 would make time.NewTicker panic in the fan controller)
const invalidTestConfig = `
fanController:
  adjustmentTickRate: 0s
` + validTestConfig

// useConfigFile writes content to a new config file and makes viper use it (until the end of the test).
// Returns the path of the file.
func useConfigFile(t *testing.T, content string) string {
	t.Helper()
	configPath := filepath.Join(t.TempDir(), "fan2go.yaml")
	writeConfigFile(t, configPath, content)
	viper.Reset()
	t.Cleanup(viper.Reset)
	require.NoError(t, configuration.InitConfig(configPath))
	return configPath
}

func writeConfigFile(t *testing.T, path string, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}

// keepCurrentConfig restores configuration.CurrentConfig at the end of the test.
func keepCurrentConfig(t *testing.T) {
	oldConfig := configuration.CurrentConfig
	t.Cleanup(func() { configuration.CurrentConfig = oldConfig })
}

// captureNotifications replaces notifyError and notifyWarning until the end of the test, and returns
// the channel the notified messages are sent to.
func captureNotifications(t *testing.T) <-chan string {
	notified := make(chan string, 100)
	capture := func(title string, format string, a ...any) {
		notified <- title + ": " + fmt.Sprintf(format, a...)
	}
	oldError, oldWarning := notifyError, notifyWarning
	notifyError, notifyWarning = capture, capture
	t.Cleanup(func() { notifyError, notifyWarning = oldError, oldWarning })
	return notified
}

func receive[T any](t *testing.T, c <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
		var zero T
		return zero
	}
}

// awaitDeferred waits until waitForReload deferred the reload (it created its ticker).
func awaitDeferred(t *testing.T, clock *util.FakeClock) {
	t.Helper()
	require.Eventually(t, func() bool { return clock.Waiters() >= 1 }, 5*time.Second, time.Millisecond, "the reload was not deferred")
}

func drain(c chan struct{}) {
	for {
		select {
		case <-c:
		default:
			return
		}
	}
}

func TestLoadNewConfiguration_InvalidConfigKeepsCurrentConfig(t *testing.T) {
	// GIVEN a config file that loads, but fails validation
	useConfigFile(t, invalidTestConfig)
	keepCurrentConfig(t)
	configuration.CurrentConfig = configuration.Configuration{DbPath: "current"}
	configuration.CurrentConfig.FanController.AdjustmentTickRate = 200 * time.Millisecond

	// WHEN
	_, err := loadNewConfiguration()

	// THEN
	assert.ErrorContains(t, err, "fanController.adjustmentTickRate must be > 0")
	assert.Equal(t, "current", configuration.CurrentConfig.DbPath)
	assert.Equal(t, 200*time.Millisecond, configuration.CurrentConfig.FanController.AdjustmentTickRate)
}

func TestLoadNewConfiguration_ValidConfigDoesNotChangeCurrentConfig(t *testing.T) {
	useConfigFile(t, validTestConfig)
	keepCurrentConfig(t)
	configuration.CurrentConfig = configuration.Configuration{DbPath: "current"}

	newConfig, err := loadNewConfiguration()

	require.NoError(t, err)
	assert.Equal(t, "valid.db", newConfig.DbPath)
	assert.Equal(t, "current", configuration.CurrentConfig.DbPath)
}

// fakeReloadController is a FanController whose initialization state is set by the test.
type fakeReloadController struct {
	controller.FanController
	id           string
	initializing atomic.Bool
	// receives a value after each IsInitializing call
	checked chan struct{}
}

func newFakeReloadController(id string, initializing bool) *fakeReloadController {
	c := &fakeReloadController{id: id, checked: make(chan struct{}, 100)}
	c.initializing.Store(initializing)
	return c
}

func (c *fakeReloadController) GetFanId() string { return c.id }

func (c *fakeReloadController) IsInitializing() bool {
	initializing := c.initializing.Load()
	c.checked <- struct{}{}
	return initializing
}

type waitForReloadResult struct {
	config     *configuration.Configuration
	appExiting bool
}

func startWaitForReload(ctx context.Context, reloadChan <-chan struct{}, controllers map[fans.Fan]controller.FanController, clock util.Clock) <-chan waitForReloadResult {
	done := make(chan waitForReloadResult, 1)
	go func() {
		config, appExiting := waitForReload(ctx, reloadChan, controllers, clock)
		done <- waitForReloadResult{config, appExiting}
	}()
	return done
}

func controllersOf(controllers ...*fakeReloadController) map[fans.Fan]controller.FanController {
	result := map[fans.Fan]controller.FanController{}
	for _, c := range controllers {
		result[&fans.FileFan{Config: configuration.FanConfig{ID: c.id}}] = c
	}
	return result
}

// An invalid config doesn't end the cycle, so the fans stay controlled by the current config.
func TestWaitForReload_InvalidConfig_KeepsCycleRunning(t *testing.T) {
	notified := captureNotifications(t)
	configPath := useConfigFile(t, invalidTestConfig)
	reloadChan := make(chan struct{}, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := startWaitForReload(ctx, reloadChan, controllersOf(newFakeReloadController("fan", false)), util.NewFakeClock(time.Unix(1000, 0)))

	// WHEN
	reloadChan <- struct{}{}

	// THEN: the user is notified, and the cycle keeps running
	assert.Contains(t, receive(t, notified, "the notification"), "adjustmentTickRate")
	assert.Empty(t, done, "an invalid config must not end the cycle")

	// WHEN: the config is fixed
	writeConfigFile(t, configPath, validTestConfig)
	reloadChan <- struct{}{}

	// THEN: the cycle ends with the new config
	result := receive(t, done, "waitForReload")
	assert.False(t, result.appExiting)
	require.NotNil(t, result.config)
	assert.Equal(t, "valid.db", result.config.DbPath)
}

func TestWaitForReload_AppExit(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	done := startWaitForReload(ctx, make(chan struct{}), controllersOf(newFakeReloadController("fan", false)), util.NewFakeClock(time.Unix(1000, 0)))

	cancel()

	result := receive(t, done, "waitForReload")
	assert.True(t, result.appExiting)
	assert.Nil(t, result.config)
}

// A reload during the analysis of a fan waits until the analysis finished, instead of starting it over.
func TestWaitForReload_DeferredWhileAFanIsInitializing(t *testing.T) {
	captureNotifications(t)
	useConfigFile(t, validTestConfig)
	clock := util.NewFakeClock(time.Unix(1000, 0))
	reloadChan := make(chan struct{}, 1)
	initializing := newFakeReloadController("initializing", true)
	idle := newFakeReloadController("idle", false)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := startWaitForReload(ctx, reloadChan, controllersOf(initializing, idle), clock)

	// WHEN: a valid config arrives while a fan is analyzed
	reloadChan <- struct{}{}

	// THEN: the reload is deferred: it checks again on every tick
	awaitDeferred(t, clock)
	assert.Empty(t, done)
	for range 3 {
		drain(initializing.checked)
		clock.Advance(deferredReloadCheckInterval)
		receive(t, initializing.checked, "the next check")
		assert.Empty(t, done, "the reload must wait for the analysis")
	}

	// WHEN: the analysis finished
	initializing.initializing.Store(false)
	clock.Advance(deferredReloadCheckInterval)

	// THEN: the deferred config is applied
	result := receive(t, done, "waitForReload")
	assert.False(t, result.appExiting)
	require.NotNil(t, result.config)
	assert.Equal(t, "valid.db", result.config.DbPath)
}

func TestWaitForReload_Deferred_AppExitDoesNotWait(t *testing.T) {
	captureNotifications(t)
	useConfigFile(t, validTestConfig)
	clock := util.NewFakeClock(time.Unix(1000, 0))
	reloadChan := make(chan struct{}, 1)
	ctx, cancel := context.WithCancel(context.Background())
	done := startWaitForReload(ctx, reloadChan, controllersOf(newFakeReloadController("fan", true)), clock)
	reloadChan <- struct{}{}
	awaitDeferred(t, clock)

	cancel()

	result := receive(t, done, "waitForReload")
	assert.True(t, result.appExiting)
}

// A reload request while a reload is deferred reads the file again: the newest valid config is applied,
// and an invalid one drops the deferred config.
func TestWaitForReload_Deferred_NewRequestReplacesOrDropsTheDeferredConfig(t *testing.T) {
	notified := captureNotifications(t)
	configPath := useConfigFile(t, validTestConfig)
	clock := util.NewFakeClock(time.Unix(1000, 0))
	reloadChan := make(chan struct{}, 1)
	fan := newFakeReloadController("fan", true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := startWaitForReload(ctx, reloadChan, controllersOf(fan), clock)
	reloadChan <- struct{}{}
	awaitDeferred(t, clock)

	// WHEN: the file becomes invalid, and then the analysis finishes
	writeConfigFile(t, configPath, invalidTestConfig)
	reloadChan <- struct{}{}
	assert.Contains(t, receive(t, notified, "the notification"), "deferred reload")
	fan.initializing.Store(false)
	// THEN: nothing is deferred anymore (no ticker), so nothing is applied when the analysis finishes
	require.Eventually(t, func() bool { return clock.Waiters() == 0 }, 5*time.Second, time.Millisecond)
	assert.Empty(t, done)

	// WHEN: a newer valid config arrives
	writeConfigFile(t, configPath, strings.Replace(validTestConfig, "valid.db", "newest.db", 1))
	reloadChan <- struct{}{}

	// THEN: the newest config is applied, never the dropped one
	result := receive(t, done, "waitForReload")
	require.NotNil(t, result.config)
	assert.Equal(t, "newest.db", result.config.DbPath)
}

func TestInitializingFans_ReturnsSortedIds(t *testing.T) {
	controllers := controllersOf(
		newFakeReloadController("b", true),
		newFakeReloadController("c", false),
		newFakeReloadController("a", true),
	)

	assert.Equal(t, []string{"a", "b"}, initializingFans(controllers))
}

func TestSettingsThatNeedARestart(t *testing.T) {
	startup := configuration.Configuration{
		DbPath:    "/var/lib/fan2go/fan2go.db",
		Profiling: configuration.ProfilingConfig{Enabled: true, Host: "127.0.0.1", Port: 6060},
	}
	tests := []struct {
		name   string
		change func(c *configuration.Configuration)
		want   []string
	}{
		{"unchanged", func(c *configuration.Configuration) {}, nil},
		{"other keys", func(c *configuration.Configuration) { c.RpmPollingRate = time.Hour }, nil},
		{"dbPath", func(c *configuration.Configuration) { c.DbPath = "/tmp/other.db" }, []string{"dbPath"}},
		{"profiling", func(c *configuration.Configuration) {
			c.Profiling = configuration.ProfilingConfig{Enabled: false, Host: "0.0.0.0", Port: 1}
		}, []string{"profiling.enabled", "profiling.host", "profiling.port"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			newConfig := startup
			tt.change(&newConfig)
			assert.Equal(t, tt.want, settingsThatNeedARestart(startup, newConfig))
		})
	}

	// the address of a profiling webserver that doesn't run doesn't matter
	disabled := configuration.Configuration{Profiling: configuration.ProfilingConfig{Host: "127.0.0.1", Port: 6060}}
	newConfig := disabled
	newConfig.Profiling.Port = 1
	assert.Empty(t, settingsThatNeedARestart(disabled, newConfig))
}

// If a reload request and the shutdown arrive at the same time, the shutdown wins: the fans aren't handed
// over to new controllers that would stop right away.
func TestWaitForReload_ShutdownWinsOverASimultaneousReload(t *testing.T) {
	useConfigFile(t, validTestConfig)
	for range 20 {
		reloadChan := make(chan struct{}, 1)
		reloadChan <- struct{}{}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		config, appExiting := waitForReload(ctx, reloadChan, controllersOf(newFakeReloadController("fan", false)), util.NewFakeClock(time.Unix(1000, 0)))

		assert.True(t, appExiting)
		assert.Nil(t, config)
	}
}

// A changed restart-only setting is warned about on the reload that changes it, not again on later reloads.
func TestChangedSettingsThatNeedARestart(t *testing.T) {
	startup := configuration.Configuration{DbPath: "a.db"}
	changed := configuration.Configuration{DbPath: "b.db"}

	assert.Equal(t, []string{"dbPath"}, changedSettingsThatNeedARestart(startup, startup, changed))
	assert.Empty(t, changedSettingsThatNeedARestart(startup, changed, changed), "unchanged by this reload")
	assert.Equal(t, []string{"dbPath"}, changedSettingsThatNeedARestart(startup, changed, configuration.Configuration{DbPath: "c.db"}))
	assert.Empty(t, changedSettingsThatNeedARestart(startup, changed, startup), "back to the value in effect")
}

// runCountingController counts the calls of Run.
type runCountingController struct {
	controller.FanController
	runs atomic.Int32
}

func (c *runCountingController) Run(ctx context.Context) error {
	c.runs.Add(1)
	<-ctx.Done()
	return ctx.Err()
}
func (c *runCountingController) GetFanId() string     { return "fan" }
func (c *runCountingController) IsInitializing() bool { return false }

// A shutdown that arrives while a reload creates the new objects doesn't start another cycle
// (which would take over the fans only to hand them back right away).
func TestRunOrchestrator_CancelledContext_StartsNoCycle(t *testing.T) {
	keepCurrentConfig(t)
	configuration.CurrentConfig = configuration.Configuration{TempSensorPollingRate: time.Hour}
	reg := registry.NewRegistry()
	fan := &fans.FileFan{Config: configuration.FanConfig{ID: "fan"}}
	reg.RegisterFan(fan)
	evaluator, err := newCurveEvaluator(reg, time.Second)
	require.NoError(t, err)
	fanController := &runCountingController{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err = runOrchestrator(ctx, make(chan struct{}), nil, reg, map[fans.Fan]controller.FanController{fan: fanController}, evaluator)

	assert.NoError(t, err)
	assert.Equal(t, int32(0), fanController.runs.Load())
}

// panicOnReloadController is a fan controller that hands its fan back when it stops, and whose IsInitializing
// panics (the orchestrator calls it when a reload request arrives).
type panicOnReloadController struct {
	controller.FanController
	started    chan struct{}
	handedBack atomic.Bool
}

func (c *panicOnReloadController) Run(ctx context.Context) error {
	close(c.started)
	<-ctx.Done()
	c.handedBack.Store(true)
	return nil
}
func (c *panicOnReloadController) GetFanId() string     { return "fan" }
func (c *panicOnReloadController) IsInitializing() bool { panic("test panic") }

// A panic in the orchestrator doesn't crash the process while fan controllers run: it is returned as an error,
// after the fan controllers stopped and handed back their fans.
func TestRunOrchestrator_Panic_HandsBackTheFansAndReturnsAnError(t *testing.T) {
	keepCurrentConfig(t)
	useConfigFile(t, validTestConfig)
	configuration.CurrentConfig = configuration.Configuration{TempSensorPollingRate: time.Hour}
	reg := registry.NewRegistry()
	fan := &fans.FileFan{Config: configuration.FanConfig{ID: "fan"}}
	reg.RegisterFan(fan)
	evaluator, err := newCurveEvaluator(reg, time.Hour)
	require.NoError(t, err)
	fanController := &panicOnReloadController{started: make(chan struct{})}
	reloadChan := make(chan struct{}, 1)
	done := make(chan error, 1)
	go func() {
		done <- runOrchestrator(context.Background(), reloadChan, nil, reg, map[fans.Fan]controller.FanController{fan: fanController}, evaluator)
	}()
	receive(t, fanController.started, "the fan controller to start")

	// WHEN: a reload request makes the orchestrator panic
	reloadChan <- struct{}{}

	// THEN
	err = receive(t, done, "runOrchestrator")
	assert.ErrorContains(t, err, "panic in orchestrator: test panic")
	assert.True(t, fanController.handedBack.Load(), "the fan controller must have stopped before runOrchestrator returned")
}

func TestRecoverActorPanic_ReturnsThePanicAsError(t *testing.T) {
	err := recoverActorPanic("signal handler", func() error { panic("test panic") })()
	assert.EqualError(t, err, "panic in signal handler: test panic")
	assert.NoError(t, recoverActorPanic("signal handler", func() error { return nil })())
}

// A reload requested by the watcher for missing hwmon devices fails to create the objects of the valid config: the
// next cycle doesn't request it again for the fan whose device appeared (every reload releases all fans), but keeps
// watching the missing sensors.
func TestRunOrchestrator_FailedReloadForAppearedFan_IsNotRequestedAgain(t *testing.T) {
	run := startOrchestratorWithMissingFan(t, func(int32) bool { return false })

	// the first scan finds the device of the fan and requests the reload, which fails
	blockUntil(t, run.clock, 1)
	run.clock.Advance(missingHwmonFirstCheckDelay)
	run.awaitApplies(t, 1)

	// WHEN: the watcher of the next cycle scans again
	blockUntil(t, run.clock, 1)
	run.clock.Advance(missingHwmonFirstCheckDelay)

	// THEN: it keeps waiting for the sensor. A requested reload would have failed again before the watcher of the
	// cycle after it waits on the clock.
	blockUntil(t, run.clock, 1)
	assert.Equal(t, 2, run.chips.scanCount())
	assert.Equal(t, int32(1), run.applies.Load())
}

// After a failed reload, the next reload that succeeds makes the watcher request a reload for a fan whose device
// appeared again.
func TestRunOrchestrator_SuccessfulReloadAfterAFailedOne_WatchesTheFansAgain(t *testing.T) {
	run := startOrchestratorWithMissingFan(t, func(call int32) bool { return call == 2 })

	// the first scan finds the device of the fan and requests the reload, which fails
	blockUntil(t, run.clock, 1)
	run.clock.Advance(missingHwmonFirstCheckDelay)
	run.awaitApplies(t, 1)

	// WHEN: another reload (e.g. a change of the config file) succeeds, with a registry that lists the fan as missing
	// (as the hwmon scan of the test doesn't create it)
	blockUntil(t, run.clock, 1)
	run.reloadChan <- struct{}{}
	run.awaitApplies(t, 2)

	// THEN: the watcher of the new cycle requests a reload for the fan (the watcher of the cycle before left a
	// pending After channel behind)
	blockUntil(t, run.clock, 2)
	run.clock.Advance(missingHwmonFirstCheckDelay)
	run.awaitApplies(t, 3)
}

// orchestratorWithMissingFan is a runOrchestrator whose registry lists a missing hwmon fan and a missing hwmon
// sensor. The device of the fan appears on the first scan, the one of the sensor never.
type orchestratorWithMissingFan struct {
	clock      *util.FakeClock
	chips      *switchableHwmonChips
	reloadChan chan struct{}
	applies    atomic.Int32
}

// startOrchestratorWithMissingFan starts runOrchestrator until the end of the test. Its reloads succeed if
// succeeds returns true for the number of the call of applyConfigurationFunc (from 1), and fail otherwise. A
// successful reload returns a new registry that lists the same missing fan and sensor (the same objects every time,
// so only one reload may succeed).
func startOrchestratorWithMissingFan(t *testing.T, succeeds func(call int32) bool) *orchestratorWithMissingFan {
	keepCurrentConfig(t)
	useConfigFile(t, validTestConfig)
	captureNotifications(t)
	configuration.CurrentConfig = configuration.Configuration{TempSensorPollingRate: time.Hour}
	run := &orchestratorWithMissingFan{
		clock:      util.NewFakeClock(time.Unix(0, 0)),
		chips:      useSwitchableHwmonChips(t),
		reloadChan: make(chan struct{}, 1),
	}
	chip := amdgpuChip()
	chip.Sensors = nil
	run.chips.set(chip)
	previousClock := missingHwmonWatcherClock
	missingHwmonWatcherClock = run.clock
	t.Cleanup(func() { missingHwmonWatcherClock = previousClock })
	// created here: require must not be called from the goroutine of the orchestrator
	newReg, newFanControllers, newEvaluator := newRegistryWithMissingFan(t)
	previousApply := applyConfigurationFunc
	applyConfigurationFunc = func(persistence.Persistence, configuration.Configuration) (*registry.Registry, map[fans.Fan]controller.FanController, *curves.CurveEvaluator, error) {
		if !succeeds(run.applies.Add(1)) {
			return nil, nil, nil, errors.New("test error")
		}
		return newReg, newFanControllers, newEvaluator, nil
	}
	t.Cleanup(func() { applyConfigurationFunc = previousApply })

	reg, fanControllers, evaluator := newRegistryWithMissingFan(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- runOrchestrator(ctx, run.reloadChan, nil, reg, fanControllers, evaluator)
	}()
	t.Cleanup(func() {
		cancel()
		require.NoError(t, receive(t, done, "runOrchestrator"))
	})
	return run
}

func (run *orchestratorWithMissingFan) awaitApplies(t *testing.T, n int32) {
	t.Helper()
	require.Eventually(t, func() bool { return run.applies.Load() == n }, 5*time.Second, time.Millisecond)
}

// newRegistryWithMissingFan returns a registry with a file fan, a missing hwmon fan and a missing hwmon sensor, and
// the fan controller and curve evaluator for it.
func newRegistryWithMissingFan(t *testing.T) (*registry.Registry, map[fans.Fan]controller.FanController, *curves.CurveEvaluator) {
	reg := registry.NewRegistry()
	fan := &fans.FileFan{Config: configuration.FanConfig{ID: "fan"}}
	reg.RegisterFan(fan)
	registerUnresolvedGpuSensor(t, reg)
	reg.AddMissingHwmonFan(gpuFanConfig())
	evaluator, err := newCurveEvaluator(reg, time.Hour)
	require.NoError(t, err)
	return reg, map[fans.Fan]controller.FanController{fan: &runCountingController{}}, evaluator
}

// blockUntil is clock.BlockUntil(n), but fails the test instead of hanging if the clock doesn't get n waiters
func blockUntil(t *testing.T, clock *util.FakeClock, n int) {
	t.Helper()
	waiting := make(chan struct{})
	go func() {
		clock.BlockUntil(n)
		close(waiting)
	}()
	receive(t, waiting, fmt.Sprintf("%d waiters on the clock", n))
}
