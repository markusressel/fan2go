package persistence

// SavedPwmMaps are the saved pwmMap and setPwmToGetPwmMap of a fan, nil if they are not saved (or corrupt).
// They are loaded when a fan controller starts, so that the restore on exit can map controlMode.onExit.speed
// without accessing the database.
type SavedPwmMaps struct {
	// PwmMap has exactly 256 elements, or is nil
	PwmMap            []int
	SetPwmToGetPwmMap map[int]int
}

// LoadFanSavedPwmMaps loads the saved pwmMap and setPwmToGetPwmMap of the given fan with one database access.
// Like the original state functions, it waits at most originalStateDbTimeout for the database lock.
// Maps that are missing or corrupt are nil, which is not an error.
func (p persistence) LoadFanSavedPwmMaps(fanId string) (SavedPwmMaps, error) {
	db, err := p.openPersistenceWithTimeout(originalStateDbTimeout)
	if err != nil {
		return SavedPwmMaps{}, err
	}
	defer func() { _ = db.Close() }()

	var saved SavedPwmMaps
	pwmMap, err := p.loadFanPwmMap(db, fanId)
	if err != nil && !IsMissingOrCorrupt(err) {
		return SavedPwmMaps{}, err
	}
	saved.PwmMap = pwmMap
	setPwmToGetPwmMap, err := p.loadFanSetPwmToGetPwmMap(db, fanId)
	if err != nil && !IsMissingOrCorrupt(err) {
		return SavedPwmMaps{}, err
	}
	saved.SetPwmToGetPwmMap = setPwmToGetPwmMap
	return saved, nil
}
