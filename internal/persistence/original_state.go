package persistence

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/markusressel/fan2go/internal/ui"
	bolt "go.etcd.io/bbolt"
)

const BucketFanOriginalState = "fanOriginalState"

// originalStateDbTimeout is how long the original state functions wait for the database lock.
// Shorter than for the analysis data: they run right before fan2go takes over a fan and right after
// it handed the fan back, and a locked database must not delay that for long (they are best effort).
var originalStateDbTimeout = 5 * time.Second

// FanOriginalState is the state a fan had before fan2go took control of it. It is saved when fan2go
// takes over the fan and deleted once fan2go handed the fan back, so an entry that is found on start
// means that the last run didn't hand the fan back (e.g. because it was killed).
type FanOriginalState struct {
	// Hardware identifies the device the state belongs to (see controller.originalStateHardwareKey)
	Hardware string `json:"hardware"`
	// ControlMode is the fans.ControlMode, nil if unknown
	ControlMode *int `json:"controlMode"`
	// AutomaticControlMode is the driver specific value behind the automatic control mode
	// (e.g. pwm_enable=5 of hwmon fans), nil if unknown or not applicable
	AutomaticControlMode *int `json:"automaticControlMode,omitempty"`
	// Pwm is the raw pwm value (no pwmMap applied), nil if unknown
	Pwm *int `json:"pwm"`
	// Fan is the part of the fan config that is needed to find the device and hand it back (the device and
	// controlMode), as it was when the state was saved. With it, the state can be applied without the current
	// config, e.g. if the fan was removed from it or the config is invalid. nil in states saved by fan2go
	// versions that didn't save it.
	Fan *FanOriginalStateFan `json:"fan,omitempty"`
	// FanUnreadable is true if the entry has a saved fan config that can't be read (e.g. it was saved by a newer
	// version of fan2go). Fan is nil then, but the entry must not be deleted for that reason: the saved state
	// itself is fine.
	FanUnreadable bool `json:"-"`
	// Trusted is true if the state was read from a database that passed the permission check (CheckDatabaseTrust,
	// checked on the file that was read): only then may its saved fan config decide which command fan2go runs or
	// which file it writes. Not saved. False for states that weren't read by LoadFanOriginalState(s), and if the
	// check failed (UntrustedReason is the reason then).
	Trusted bool `json:"-"`
	// UntrustedReason is why the permission check of the database failed, nil if it passed or didn't run
	UntrustedReason error `json:"-"`
}

// setTrust sets Trusted and UntrustedReason from the result of the permission check of the database.
func (s *FanOriginalState) setTrust(trustErr error) {
	s.Trusted = trustErr == nil
	s.UntrustedReason = trustErr
}

// fanOriginalStateJSON is FanOriginalState with the saved fan config not decoded yet: an error in it must not make
// the whole entry unreadable (see decodeFanOriginalState).
type fanOriginalStateJSON struct {
	FanOriginalState
	Fan json.RawMessage `json:"fan,omitempty"`
}

func (s FanOriginalState) validate() error {
	// only fans.ControlModeDisabled, ControlModePWM and ControlModeAutomatic are saved
	if s.ControlMode != nil && (*s.ControlMode < 0 || *s.ControlMode > 2) {
		return fmt.Errorf("invalid control mode %d", *s.ControlMode)
	}
	if s.Pwm != nil && (*s.Pwm < 0 || *s.Pwm > 255) {
		return fmt.Errorf("invalid pwm value %d", *s.Pwm)
	}
	return nil
}

// SaveFanOriginalState saves the original state of the given fan, overwriting a saved one.
func (p persistence) SaveFanOriginalState(fanId string, state FanOriginalState) error {
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	db, err := p.openPersistenceWithTimeout(originalStateDbTimeout)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()

	return db.Update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists([]byte(BucketFanOriginalState))
		if err != nil {
			return fmt.Errorf("create bucket: %s", err)
		}
		return b.Put([]byte(fanId), data)
	})
}

// LoadFanOriginalState loads the saved original state of the given fan, with the result of the permission check of
// the database file it was read from (FanOriginalState.Trusted).
// Returns os.ErrNotExist if there is none, and ErrCorruptData (after deleting it) if it can't be read.
func (p persistence) LoadFanOriginalState(fanId string) (FanOriginalState, error) {
	var file *os.File
	db, err := p.openPersistenceFile(originalStateDbTimeout, &file)
	if err != nil {
		return FanOriginalState{}, err
	}
	defer func() { _ = db.Close() }()
	trustErr := trustOfOpenedFile(p.dbPath, file)

	var state FanOriginalState
	err = db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte(BucketFanOriginalState))
		if b == nil {
			return os.ErrNotExist
		}
		v := b.Get([]byte(fanId))
		if v == nil {
			return os.ErrNotExist
		}
		decoded, decodeErr := decodeFanOriginalState(fanId, v)
		state = decoded
		return decodeErr
	})
	if errors.Is(err, ErrCorruptData) {
		deleteCorruptKey(db, BucketFanOriginalState, fanId)
		return FanOriginalState{}, err
	}
	if err != nil {
		return FanOriginalState{}, err
	}
	state.setTrust(trustErr)
	return state, nil
}

// LoadFanOriginalStates loads the saved original states of all fans, by fan id, with the result of the permission
// check of the database file they were read from (FanOriginalState.Trusted).
// Corrupt entries are skipped, logged and deleted.
func (p persistence) LoadFanOriginalStates() (map[string]FanOriginalState, error) {
	var file *os.File
	db, err := p.openPersistenceFile(originalStateDbTimeout, &file)
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()
	// the file that is read, not the path: it can't be swapped between the check and the read
	trustErr := trustOfOpenedFile(p.dbPath, file)

	result := map[string]FanOriginalState{}
	var corrupt []string
	err = db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte(BucketFanOriginalState))
		if b == nil {
			return nil
		}
		return b.ForEach(func(k, v []byte) error {
			state, err := decodeFanOriginalState(string(k), v)
			if err == nil {
				state.setTrust(trustErr)
				result[string(k)] = state
			} else {
				corrupt = append(corrupt, string(k))
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	for _, key := range corrupt {
		deleteCorruptKey(db, BucketFanOriginalState, key)
	}
	return result, nil
}

// DeleteFanOriginalState deletes the saved original state of the given fan (a no-op if there is none).
func (p persistence) DeleteFanOriginalState(fanId string) error {
	db, err := p.openPersistenceWithTimeout(originalStateDbTimeout)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()

	return db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte(BucketFanOriginalState))
		if b == nil {
			return nil
		}
		return b.Delete([]byte(fanId))
	})
}

func decodeFanOriginalState(fanId string, v []byte) (FanOriginalState, error) {
	var stored fanOriginalStateJSON
	err := json.Unmarshal(v, &stored)
	if err == nil {
		err = stored.validate()
	}
	if err != nil {
		ui.Warning("Unable to read saved original state of fan %s: %v", fanId, err)
		return FanOriginalState{}, fmt.Errorf("%w: original state of %s: %v", ErrCorruptData, fanId, err)
	}
	state := stored.FanOriginalState
	if len(stored.Fan) > 0 && string(stored.Fan) != "null" {
		fan, err := decodeFanOriginalStateFan(stored.Fan)
		if err != nil {
			// keep the state, it just can't be handed back without the config of the fan
			ui.Warning("Unable to read the saved fan config of the original state of fan %s, using the state without it: %v", fanId, err)
			state.FanUnreadable = true
		} else {
			state.Fan = fan
		}
	}
	return state, nil
}
