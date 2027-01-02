//go:build !linux && !darwin

package schedstream

import "errors"

var errNoSocketInfo = errors.New("schedstream: the operating system offers no information of a connection")

// info knows nothing here: Windows and the other systems report no round trip of a socket.
func (s *socket) info() (sockInfo, bool) { return sockInfo{acked: -1}, false }

func (s *socket) bound() error { return errNoSocketInfo }
