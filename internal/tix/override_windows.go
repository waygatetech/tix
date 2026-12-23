package tix

import "errors"

// Hash refuses on Windows, where tix cannot check that only an administrator
// can change the file.
func (f RootHashFile) Hash() ([]byte, error) {
	return nil, errors.New("tix override is not supported on Windows")
}
