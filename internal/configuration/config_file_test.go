package configuration

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/mitchellh/go-homedir"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDetectAndReadConfigFile_MissingFileHasHint(t *testing.T) {
	viper.Reset()
	t.Cleanup(viper.Reset)
	// GIVEN a config path that doesn't exist
	path := filepath.Join(t.TempDir(), "fan2go.yaml")
	viper.SetConfigFile(path)

	// WHEN
	_, err := DetectAndReadConfigFile()

	// THEN the error is a config error that tells the user how to create the config file
	require.Error(t, err)
	assert.True(t, IsConfigError(err))
	assert.Contains(t, err.Error(), "Create the config file "+path+" ")
	assert.Contains(t, err.Error(), "/usr/share/doc/fan2go/fan2go.yaml.example (.deb, .rpm)")
	assert.Contains(t, err.Error(), "/usr/share/fan2go/fan2go.yaml (AUR)")
}

func TestDetectAndReadConfigFile_NotFoundInSearchPathsHasHint(t *testing.T) {
	viper.Reset()
	t.Cleanup(viper.Reset)
	// GIVEN no config file in the search paths
	viper.SetConfigName("fan2go")
	viper.AddConfigPath(t.TempDir())

	// WHEN
	_, err := DetectAndReadConfigFile()

	// THEN
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Create the config file /etc/fan2go/fan2go.yaml")
}

func TestDetectAndReadConfigFile_InvalidFileHasNoHint(t *testing.T) {
	viper.Reset()
	t.Cleanup(viper.Reset)
	// GIVEN a config file that exists but can't be parsed
	path := filepath.Join(t.TempDir(), "fan2go.yaml")
	require.NoError(t, os.WriteFile(path, []byte("fans: [\n"), 0o600))
	viper.SetConfigFile(path)

	// WHEN
	_, err := DetectAndReadConfigFile()

	// THEN
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "fan2go.yaml.example")
}

func TestInitConfig_SearchPathOrder(t *testing.T) {
	homedir.DisableCache = true
	t.Cleanup(func() { homedir.DisableCache = false })
	home := t.TempDir()
	t.Setenv("HOME", home)
	cwd := t.TempDir()
	t.Chdir(cwd)
	homeConfig := filepath.Join(home, "fan2go.yaml")
	require.NoError(t, os.WriteFile(homeConfig, []byte("dbPath: /tmp/home.db\n"), 0o600))
	// a hidden file or directory in $HOME is not searched
	require.NoError(t, os.WriteFile(filepath.Join(home, ".fan2go.yaml"), []byte("dbPath: /tmp/hidden.db\n"), 0o600))

	read := func() string {
		viper.Reset()
		t.Cleanup(viper.Reset)
		require.NoError(t, InitConfig(""))
		path, err := DetectAndReadConfigFile()
		require.NoError(t, err)
		return path
	}

	// GIVEN only $HOME/fan2go.yaml THEN it is used
	assert.Equal(t, homeConfig, read())

	// GIVEN also ./fan2go.yaml THEN it comes first
	cwdConfig := filepath.Join(cwd, "fan2go.yaml")
	require.NoError(t, os.WriteFile(cwdConfig, []byte("dbPath: /tmp/cwd.db\n"), 0o600))
	assert.Equal(t, cwdConfig, read())
}

func TestConfigSearchPathsDescription(t *testing.T) {
	assert.Equal(t, "./, $HOME/ and /etc/fan2go/", ConfigSearchPathsDescription())
}

func TestInitConfig_SearchesConfigSearchPaths(t *testing.T) {
	homedir.DisableCache = true
	t.Cleanup(func() { homedir.DisableCache = false })
	home := t.TempDir()
	t.Setenv("HOME", home)
	cwd := t.TempDir()
	t.Chdir(cwd)
	viper.Reset()
	t.Cleanup(viper.Reset)

	require.NoError(t, InitConfig(""))

	// viper doesn't export its search paths
	paths := reflect.ValueOf(viper.GetViper()).Elem().FieldByName("configPaths")
	require.True(t, paths.IsValid(), "viper has no configPaths field anymore")
	var actual []string
	for i := range paths.Len() {
		actual = append(actual, paths.Index(i).String())
	}
	assert.Equal(t, []string{cwd, home, "/etc/fan2go"}, actual)
	assert.Equal(t, []string{".", "$HOME", "/etc/fan2go"}, ConfigSearchPaths)
}
