//go:build linux

package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

func bootID() string {
	b, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
	return strings.TrimSpace(string(b))
}

// checkComputerLogin checks username/password against this machine's own
// accounts (PAM, through su run as "nobody" on a pseudo-terminal) and that the
// account is an administrator (root, or in the sudo / admin / wheel group).
func checkComputerLogin(username, password string) error {
	if username == "" || password == "" || strings.ContainsAny(username, " \t\n/:") || strings.HasPrefix(username, "-") {
		return errors.New("no username or password")
	}
	u, err := user.Lookup(username)
	if err != nil {
		return errors.New("no such user on this computer")
	}
	if !isAdminUser(u) {
		return errors.New("that user isn't an administrator here (needs to be in the sudo group)")
	}
	su, err := exec.LookPath("su")
	if err != nil {
		return errors.New("su not found on this computer")
	}
	nb, err := user.Lookup("nobody")
	if err != nil {
		return errors.New("no 'nobody' user to check the password with")
	}
	uid, _ := strconv.Atoi(nb.Uid)
	gid, _ := strconv.Atoi(nb.Gid)
	m, s, err := openPTY()
	if err != nil {
		return err
	}
	defer m.Close()
	cmd := exec.Command(su, username, "-c", "true")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = s, s, s
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LANG=C", "LC_ALL=C"}
	cmd.Dir = "/"
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0,
		Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid), Groups: []uint32{}}}
	if err := cmd.Start(); err != nil {
		s.Close()
		return err
	}
	s.Close()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var out bytes.Buffer
	buf := make([]byte, 256)
	sent := false
	deadline := time.Now().Add(25 * time.Second)
	for time.Now().Before(deadline) {
		_ = m.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
		n, rerr := m.Read(buf)
		out.Write(buf[:n])
		if !sent && strings.Contains(strings.ToLower(out.String()), "assword") {
			_, _ = m.Write([]byte(password + "\n"))
			sent = true
		}
		select {
		case err := <-done:
			if err == nil && sent {
				return nil
			}
			return errors.New("wrong username or password")
		default:
		}
		if rerr != nil && !errors.Is(rerr, os.ErrDeadlineExceeded) && rerr != io.EOF {
			time.Sleep(100 * time.Millisecond)
		}
	}
	_ = cmd.Process.Kill()
	return errors.New("the password check timed out")
}

func isAdminUser(u *user.User) bool {
	if u.Uid == "0" {
		return true
	}
	gids, err := u.GroupIds()
	if err != nil {
		return false
	}
	for _, g := range gids {
		if grp, err := user.LookupGroupId(g); err == nil {
			switch grp.Name {
			case "sudo", "admin", "wheel":
				return true
			}
		}
	}
	return false
}

func openPTY() (master, slave *os.File, err error) {
	m, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, nil, err
	}
	var unlock int32
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, m.Fd(), syscall.TIOCSPTLCK, uintptr(unsafe.Pointer(&unlock))); e != 0 {
		m.Close()
		return nil, nil, e
	}
	var n uint32
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, m.Fd(), syscall.TIOCGPTN, uintptr(unsafe.Pointer(&n))); e != 0 {
		m.Close()
		return nil, nil, e
	}
	s, err := os.OpenFile("/dev/pts/"+strconv.Itoa(int(n)), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		m.Close()
		return nil, nil, err
	}
	return m, s, nil
}

// replaceProgram puts newBin in place of exe (the old one is kept as exe.old).
func replaceProgram(exe, newBin string) error {
	if err := copyFile(exe, exe+".old", 0o755); err != nil {
		return err
	}
	return copyFile(newBin, exe, 0o755)
}

func restartService() error {
	out, err := exec.Command("systemctl", "--no-block", "restart", progName).CombinedOutput()
	if err != nil {
		return fmt.Errorf("restart: %v %s", err, out)
	}
	return nil
}

func rebootComputer() error {
	if out, err := exec.Command("systemctl", "reboot").CombinedOutput(); err != nil {
		if out2, err2 := exec.Command("shutdown", "-r", "now").CombinedOutput(); err2 != nil {
			return fmt.Errorf("%v %s / %v %s", err, out, err2, out2)
		}
	}
	return nil
}
