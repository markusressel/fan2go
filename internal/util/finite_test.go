package util

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestIsFinite(t *testing.T) {
	assert.True(t, IsFinite(0))
	assert.True(t, IsFinite(-42.5))
	assert.True(t, IsFinite(math.MaxFloat64))
	assert.False(t, IsFinite(math.NaN()))
	assert.False(t, IsFinite(math.Inf(1)))
	assert.False(t, IsFinite(math.Inf(-1)))
}

func TestParseFiniteFloat(t *testing.T) {
	for text, expected := range map[string]float64{"42000": 42000, "-1.5": -1.5, "1e3": 1000} {
		value, err := ParseFiniteFloat(text)
		assert.NoError(t, err, text)
		assert.Equal(t, expected, value, text)
	}

	// strconv.ParseFloat accepts these
	for _, text := range []string{"NaN", "nan", "Inf", "+Inf", "-Inf", "infinity", "-infinity"} {
		value, err := ParseFiniteFloat(text)
		assert.ErrorIs(t, err, ErrNotFinite, text)
		assert.Equal(t, 0.0, value, text)
	}

	for _, text := range []string{"", "abc", "1e400"} {
		value, err := ParseFiniteFloat(text)
		assert.Error(t, err, text)
		assert.Equal(t, 0.0, value, text)
	}
}
