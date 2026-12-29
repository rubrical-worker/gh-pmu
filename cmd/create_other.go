//go:build !windows

package cmd

import "errors"

// driveShare is never reached off Windows, where no path has a drive letter.
func driveShare(string) (string, error) {
	return "", errors.New("drive letters are a Windows feature")
}
