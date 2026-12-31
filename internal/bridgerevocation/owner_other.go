//go:build !unix

package bridgerevocation

import "errors"

// ownedByThisUser has no owner to compare where there are no Unix user IDs.
func ownedByThisUser(string) error { return nil }

var errPeerUnsupported = errors.New("the service's revocation folder can be checked only on Unix")

func (Peer) inspect() error              { return errPeerUnsupported }
func (Peer) lock() (func(), error)       { return nil, errPeerUnsupported }
func (Peer) repair() ([]string, error)   { return nil, errPeerUnsupported }
func (Peer) read(string) ([]byte, error) { return nil, errPeerUnsupported }
