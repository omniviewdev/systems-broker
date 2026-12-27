package policyengine

import (
	"os/user"
	"strconv"
)

// lookupOwner resolves an owner name through the operating system's user
// database. A name that does not exist on the target matches no file.
func lookupOwner(name string) (uint32, bool) {
	account, err := user.Lookup(name)
	if err != nil {
		return 0, false
	}
	uid, err := strconv.ParseUint(account.Uid, 10, 32)
	if err != nil {
		return 0, false
	}
	return uint32(uid), true
}
