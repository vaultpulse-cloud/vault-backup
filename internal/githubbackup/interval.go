package githubbackup

import (
	"fmt"
	"regexp"
	"strconv"
	"time"
)

var intervalPattern = regexp.MustCompile(`^([1-9][0-9]*)([dhm])$`)

// ParseBackupInterval accepts whole days, hours or minutes, with a one-minute minimum.
func ParseBackupInterval(value string) (time.Duration, error) {
	match := intervalPattern.FindStringSubmatch(value)
	if match == nil {
		return 0, fmt.Errorf("use a positive whole number followed by d, h or m, such as 1d, 24h or 1m")
	}
	unit := time.Minute
	switch match[2] {
	case "d":
		unit = 24 * time.Hour
	case "h":
		unit = time.Hour
	}
	count, err := strconv.ParseInt(match[1], 10, 64)
	if err != nil || count > int64((1<<63-1)/unit) {
		return 0, fmt.Errorf("backup interval is too large")
	}
	return time.Duration(count) * unit, nil
}

func EffectiveBackupInterval(workspace, override string) (time.Duration, error) {
	if override != "" {
		return ParseBackupInterval(override)
	}
	return ParseBackupInterval(workspace)
}
