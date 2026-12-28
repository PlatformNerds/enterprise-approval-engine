package action

import (
	"crypto/rand"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

// SetOutputs writes outputs to the GitHub Actions output file. Every value uses
// a random delimiter, so a value with newlines cannot define further outputs.
func SetOutputs(outputs map[string]string) error {
	path := os.Getenv("GITHUB_OUTPUT")
	if path == "" {
		return nil
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) // #nosec G304 G703 -- set by the runner
	if err != nil {
		return fmt.Errorf("failed to open GITHUB_OUTPUT: %w", err)
	}
	for _, name := range slices.Sorted(maps.Keys(outputs)) {
		delimiter := "EOF_" + rand.Text()
		if _, err := fmt.Fprintf(f, "%s<<%s\n%s\n%s\n", name, delimiter, outputs[name], delimiter); err != nil {
			_ = f.Close()
			return fmt.Errorf("failed to write output %s: %w", name, err)
		}
	}
	return f.Close()
}

// Warn prints a warning annotation in the workflow log.
func Warn(format string, args ...any) {
	msg := strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A").Replace(fmt.Sprintf(format, args...))
	fmt.Println("::warning::" + msg)
}

// GetInput gets an action input from the environment.
func GetInput(name string) string {
	return strings.TrimSpace(os.Getenv("INPUT_" + strings.ToUpper(name)))
}

// GetInputInt gets an integer input, or 0 if it is not set.
func GetInputInt(name string) (int, error) {
	value := GetInput(name)
	if value == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(value)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("input %s must be a positive number, not %q", name, value)
	}
	return n, nil
}

// GetInputBool gets a boolean input. Anything but true or false is an error, so
// that a typo can't silently turn off a protection.
func GetInputBool(name string) (bool, error) {
	switch value := strings.ToLower(GetInput(name)); value {
	case "true":
		return true, nil
	case "false", "":
		return false, nil
	default:
		return false, fmt.Errorf("input %s must be true or false, not %q", name, value)
	}
}

// GetInputDuration gets a duration input such as 24h, or 0 if it is not set.
func GetInputDuration(name string) (time.Duration, error) {
	value := GetInput(name)
	if value == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(value)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("input %s must be a duration such as 24h or 30m, not %q", name, value)
	}
	return d, nil
}
