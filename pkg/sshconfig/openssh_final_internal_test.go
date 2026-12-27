package sshconfig

import (
	"os"
	"path/filepath"
	"testing"
)

// openSSHResolution is one ssh -G result. The expectations were recorded with
// "ssh -G -F <file> prod" from OpenSSH 10.0p2 on Debian 13 and OpenSSH 10.6p1
// on Fedora, which agreed on every case. An empty user is the local account.
type openSSHResolution struct {
	name, config, system string
	host, user           string
	port                 uint16
	identitiesOnly       bool
	hashed               bool
}

// TestFinalPassMatchesOpenSSH compares Host, Match host, Match originalhost,
// and Match final with and without HostName against recorded ssh -G output.
func TestFinalPassMatchesOpenSSH(t *testing.T) {
	t.Parallel()
	cases := []openSSHResolution{
		{
			name:           "1-final-host-pattern",
			config:         "Host prod\n  HostName db.example.com\nHost *.example.com\n  User hostpattern\nMatch final host db.example.com\n  Port 2201\nMatch final originalhost prod\n  IdentitiesOnly yes\n",
			host:           "db.example.com",
			user:           "hostpattern",
			port:           2201,
			identitiesOnly: true,
			hashed:         false,
		},
		{
			name:           "2-no-final",
			config:         "Host prod\n  HostName db.example.com\nHost *.example.com\n  User hostpattern\n  Port 2210\n",
			host:           "db.example.com",
			user:           "",
			port:           22,
			identitiesOnly: false,
			hashed:         false,
		},
		{
			name:           "3-final-exact-hostname",
			config:         "Match final all\n  HashKnownHosts yes\nHost prod\n  HostName db.example.com\n  User first\nHost db.example.com\n  User second\n  Port 2205\n",
			host:           "db.example.com",
			user:           "first",
			port:           2205,
			identitiesOnly: false,
			hashed:         true,
		},
		{
			name:           "4-final-no-hostname",
			config:         "Match final all\n  HashKnownHosts yes\nHost prod\n  User aliasuser\nMatch final host prod\n  Port 2203\nMatch host prod\n  IdentitiesOnly yes\n",
			host:           "prod",
			user:           "aliasuser",
			port:           2203,
			identitiesOnly: true,
			hashed:         true,
		},
		{
			name:           "5-match-host-nonfinal",
			config:         "Host prod\n  HostName db.example.com\nMatch host db.example.com\n  User matchhost\nMatch originalhost prod\n  Port 2204\n",
			host:           "db.example.com",
			user:           "matchhost",
			port:           2204,
			identitiesOnly: false,
			hashed:         false,
		},
		{
			name:           "6-not-final",
			config:         "Match final all\n  HashKnownHosts yes\nHost prod\n  HostName db.example.com\nMatch !final\n  Port 2206\nMatch final\n  Port 2207\n  User finaluser\n",
			host:           "db.example.com",
			user:           "finaluser",
			port:           2206,
			identitiesOnly: false,
			hashed:         true,
		},
		{
			name:           "7-alias-not-in-final",
			config:         "Match final all\n  HashKnownHosts yes\nHost prod\n  HostName db.example.com\nMatch final host prod\n  User aliasfinal\nMatch final originalhost prod\n  Port 2208\n",
			host:           "db.example.com",
			user:           "",
			port:           2208,
			identitiesOnly: false,
			hashed:         true,
		},
		{
			// A HostName first set in the final pass has no effect, also not on
			// later Host and Match host criteria of that pass.
			name:   "8-hostname-final-only",
			config: "Match final all\n  HashKnownHosts yes\nHost prod\n  User first\nMatch final host prod\n  HostName db.example.com\nHost *.example.com\n  Port 2209\nMatch final host db.example.com\n  IdentitiesOnly yes\n",
			host:   "prod",
			user:   "first",
			port:   22,
			hashed: true,
		},
		{
			// A HostName first set in the final pass has no effect, also not on
			// later Host and Match host criteria of that pass.
			name:   "9-hostname-from-final-pattern",
			config: "Match final all\n  HashKnownHosts yes\nHost prod\n  User first\nMatch final originalhost prod\n  HostName db.example.com\nHost db.example.com\n  Port 2211\nMatch final host db.example.com\n  IdentitiesOnly yes\n",
			host:   "prod",
			user:   "first",
			port:   22,
			hashed: true,
		},
		{
			// Fedora's default path: its system file requests the final pass, in
			// which Host patterns match the resolved host name.
			name: "fedora-default-path", config: "Host prod\n  HostName db.example.com\nHost *.example.com\n" +
				"  User hostpattern\n  Port 2210\n",
			system: "Match final all\n\tGSSAPIAuthentication yes\n\tForwardX11Trusted yes\n\tSendEnv COLORTERM\n",
			host:   "db.example.com", user: "hostpattern", port: 2210,
		},
	}
	local, err := selectedLocalIdentity()
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			checkOpenSSHResolution(t, &test, local.username)
		})
	}
}

func checkOpenSSHResolution(t *testing.T, test *openSSHResolution, localUser string) {
	t.Helper()
	directory := t.TempDir()
	roots := []configSource{{path: filepath.Join(directory, "config")}}
	if err := os.WriteFile(roots[0].path, []byte(test.config), 0o600); err != nil {
		t.Fatal(err)
	}
	if test.system != "" {
		roots = append(roots, configSource{
			path: filepath.Join(directory, "ssh_config"), system: true, includeDir: directory,
		})
		if err := os.WriteFile(roots[1].path, []byte(test.system), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	target, err := resolveAlias(t.Context(), roots, "prod")
	if err != nil {
		t.Fatal(err)
	}
	user := test.user
	if user == "" {
		user = localUser
	}
	if target.Host != test.host || target.User != user || target.Port != test.port ||
		target.IdentitiesOnly != test.identitiesOnly || target.HashKnownHosts != test.hashed {
		t.Fatalf("resolved host %q user %q port %d identities-only %v hashed %v, ssh -G gave %q %q %d %v %v",
			target.Host, target.User, target.Port, target.IdentitiesOnly, target.HashKnownHosts,
			test.host, user, test.port, test.identitiesOnly, test.hashed)
	}
}
