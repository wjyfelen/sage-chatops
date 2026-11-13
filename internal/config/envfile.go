package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
)

// EnvSecrets names the environment variable that overrides install.env_file.
// The service definitions written by `sage-chatops install` set it.
const EnvSecrets = "SAGE_CHATOPS_ENV_FILE"

// SecretsPath returns the secrets file for the settings at file: $EnvSecrets
// when set, else install.env_file (or its default when the settings cannot
// be read).
func SecretsPath(file string) string {
	if p := os.Getenv(EnvSecrets); p != "" {
		return ExpandHome(p)
	}
	if c, err := LoadLoose(file); err == nil {
		return ExpandHome(c.Install.EnvFile)
	}
	return ExpandHome(DefaultEnvFile)
}

// LoadEnvFile exports every KEY=VALUE line of path that is not already set in
// the environment, so a value given on the command line wins. Blank lines and
// lines starting with # are skipped, a leading "export " is ignored and one
// pair of surrounding quotes is removed. A missing file is not an error.
func LoadEnvFile(path string) error {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for n, line := range strings.Split(string(raw), "\n") {
		key, val, ok, err := envLine(line)
		if err != nil {
			return fmt.Errorf("%s:%d: %w", path, n+1, err)
		}
		if _, set := os.LookupEnv(key); !ok || set {
			continue
		}
		if err := os.Setenv(key, val); err != nil {
			return fmt.Errorf("%s:%d: %w", path, n+1, err)
		}
	}
	return nil
}

// envLine parses one line; ok is false for blank lines and comments.
func envLine(line string) (key, val string, ok bool, err error) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") {
		return "", "", false, nil
	}
	key, val, found := strings.Cut(strings.TrimPrefix(line, "export "), "=")
	key = strings.TrimSpace(key)
	if !found || key == "" || strings.ContainsAny(key, " \t") {
		return "", "", false, errors.New("expected KEY=VALUE")
	}
	return key, unquote(strings.TrimSpace(val)), true, nil
}

func unquote(v string) string {
	if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
		return v[1 : len(v)-1]
	}
	return v
}
