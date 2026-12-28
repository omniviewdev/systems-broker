//go:build windows

package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	directoryPageSize  = 64
	maxDirectoryItems  = 4096
	maxSessionPaths    = 128
	maxOwnerMarkerSize = 4096
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(arguments []string) error {
	if len(arguments) == 0 {
		return nativeEcho()
	}
	if len(arguments) != 3 || (arguments[0] != "inventory" && arguments[0] != "prepared") {
		return errors.New("native fixture requires inventory or prepared, encoded directory, and encoded owner")
	}
	directory, err := base64.StdEncoding.DecodeString(arguments[1])
	if err != nil {
		return err
	}
	owner, err := base64.StdEncoding.DecodeString(arguments[2])
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(string(directory))
	if err != nil {
		return err
	}
	defer root.Close()
	paths, err := sessionDirectories(root, string(owner))
	if err != nil {
		return err
	}
	if arguments[0] == "prepared" {
		return json.NewEncoder(os.Stdout).Encode(struct {
			Prepared bool `json:"prepared"`
		}{Prepared: len(paths) != 0})
	}
	sessions := make([]uploadedSession, 0, len(paths))
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	for _, path := range paths {
		session, inspectErr := inspectSession(root, path, user.User.Sid)
		if errors.Is(inspectErr, os.ErrNotExist) {
			// The deployment removed itself after the listing: that removal is
			// what a caller polls for, so the session is gone, not an error.
			continue
		}
		if inspectErr != nil {
			return inspectErr
		}
		sessions = append(sessions, session)
	}
	return json.NewEncoder(os.Stdout).Encode(sessions)
}

func nativeEcho() error {
	var payload [256]byte
	if _, err := io.ReadFull(os.Stdin, payload[:]); err != nil {
		return fmt.Errorf("native echo did not receive 256 bytes: %w", err)
	}
	_, err := os.Stdout.Write(payload[:])
	return err
}

func sessionDirectories(root *os.Root, owner string) ([]string, error) {
	directory, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer directory.Close()
	prefix := ".systems-broker-" + owner + "-"
	var paths []string
	seen := 0
	for {
		entries, readErr := directory.ReadDir(directoryPageSize)
		seen += len(entries)
		if seen > maxDirectoryItems {
			return nil, errors.New("native fixture directory entry bound exceeded")
		}
		for _, entry := range entries {
			switch {
			case !strings.HasPrefix(entry.Name(), prefix):
				continue
			case entry.Type()&os.ModeSymlink != 0:
				return nil, errors.New("native fixture found a reparse-point session")
			case !entry.IsDir():
				continue
			case len(paths) == maxSessionPaths:
				return nil, errors.New("native fixture session bound exceeded")
			default:
				paths = append(paths, entry.Name())
			}
		}
		if errors.Is(readErr, io.EOF) {
			return paths, nil
		}
		if readErr != nil {
			return nil, readErr
		}
	}
}

type uploadedSession struct {
	Directory string `json:"directory"`
	Child     uint32 `json:"child"`
	SHA256    string `json:"sha256"`
	Size      int64  `json:"size"`
	OwnerSID  string `json:"owner_sid"`
	Private   bool   `json:"private"`
	Owner     string `json:"owner"`
	Magic     string `json:"magic"`
	Phase     string `json:"phase"`
}

func inspectSession(root *os.Root, name string, user *windows.SID) (uploadedSession, error) {
	session := uploadedSession{Directory: filepath.Join(root.Name(), name)}
	directory, err := root.OpenRoot(name)
	if err != nil {
		return session, err
	}
	defer directory.Close()
	marker, err := directory.Open(".owner")
	if err != nil {
		return session, err
	}
	defer marker.Close()
	info, err := marker.Stat()
	if err != nil {
		return session, err
	}
	var payload [maxOwnerMarkerSize]byte
	if info.Size() < 1 || info.Size() > int64(len(payload)) {
		return session, errors.New("native fixture owner marker exceeded its size bound")
	}
	data := payload[:int(info.Size())]
	if _, readErr := io.ReadFull(marker, data); readErr != nil {
		return session, readErr
	}
	var mark struct {
		Child uint32 `json:"child"`
		Owner string `json:"owner"`
		Magic string `json:"magic"`
		Phase string `json:"phase"`
	}
	if decodeErr := json.Unmarshal(data, &mark); decodeErr != nil {
		return session, decodeErr
	}
	session.Child, session.Owner, session.Magic, session.Phase = mark.Child, mark.Owner, mark.Magic, mark.Phase
	session.OwnerSID, session.Private, err = privateDirectory(directory, user)
	if err != nil {
		return session, err
	}
	broker, err := directory.Open("broker.exe")
	if errors.Is(err, os.ErrNotExist) {
		return session, nil
	}
	if err != nil {
		return session, err
	}
	defer broker.Close()
	info, err = broker.Stat()
	if err != nil {
		return session, err
	}
	hash := sha256.New()
	var buffer [32 << 10]byte
	size, err := io.CopyBuffer(hash, broker, buffer[:])
	if err != nil {
		return session, err
	}
	if size != info.Size() {
		return session, errors.New("native fixture broker changed during hashing")
	}
	session.Size, session.SHA256 = size, hex.EncodeToString(hash.Sum(nil))
	return session, nil
}

func privateDirectory(root *os.Root, user *windows.SID) (string, bool, error) {
	directory, err := root.Open(".")
	if err != nil {
		return "", false, err
	}
	defer directory.Close()
	security, err := windows.GetSecurityInfo(windows.Handle(directory.Fd()), windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return "", false, err
	}
	if security == nil {
		return "", false, errors.New("native fixture directory has no security descriptor")
	}
	owner, _, err := security.Owner()
	if err != nil {
		return "", false, err
	}
	control, _, err := security.Control()
	if err != nil {
		return "", false, err
	}
	dacl, _, err := security.DACL()
	if err != nil {
		return "", false, err
	}
	ownerSID := owner.String()
	userSID := user.String()
	private := ownerSID == userSID && control&windows.SE_DACL_PROTECTED != 0 && dacl != nil && dacl.AceCount > 0
	if dacl != nil {
		for index := range dacl.AceCount {
			var ace *windows.ACCESS_ALLOWED_ACE
			if aceErr := windows.GetAce(dacl, uint32(index), &ace); aceErr != nil {
				return "", false, aceErr
			}
			if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE ||
				(*windows.SID)(unsafe.Pointer(&ace.SidStart)).String() != userSID {
				private = false
			}
		}
	}
	runtime.KeepAlive(security)
	return ownerSID, private, nil
}
