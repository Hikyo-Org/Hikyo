//go:build !linux && !darwin

package upgradegate

import "os"

func readSavedRouteFile(string) ([]byte, error) { return nil, os.ErrNotExist }
