package main

// LTE のドングルの AT の口。ttyACM の番号は挿す順でずれるので、USB の機器 (VID:PID) と
// インターフェースの番号で見つける。開くのは使うあいだだけで、そのあいだは flock をかける
// (別の lte と同時に AT を打つと、互いの返事を読んでしまうので)

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

// 知っているドングル
type dongle struct {
	VID, PID string
	Name     string
	ATIf     string // AT の口の bInterfaceNumber
}

var dongles = []dongle{
	{"05c6", "9330", "SIMCom SIM7672G", "02"}, // ttyACM: 02 = AT、04 = 診断 (バイナリ)、06。ネットの口 (ECM) は 00
}

type found struct {
	Name  string
	USB   string // VID:PID
	AT    string // /dev/ttyACMn
	Iface string // ECM のネットの口 (enu1 など)
}

func readSys(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// sysfs から、知っているドングルの AT の口と、同じ USB の機器のネットの口を探す
func findDongle() (*found, bool) {
	ttys, _ := filepath.Glob("/sys/class/tty/ttyACM*")
	for _, t := range ttys {
		intf, err := filepath.EvalSymlinks(filepath.Join(t, "device")) // USB のインターフェース
		if err != nil {
			continue
		}
		usb := filepath.Dir(intf)
		vid, pid := readSys(filepath.Join(usb, "idVendor")), readSys(filepath.Join(usb, "idProduct"))
		num := readSys(filepath.Join(intf, "bInterfaceNumber"))
		for _, d := range dongles {
			if d.VID == vid && d.PID == pid && d.ATIf == num {
				return &found{Name: d.Name, USB: vid + ":" + pid, AT: "/dev/" + filepath.Base(t), Iface: findIface(usb)}, true
			}
		}
	}
	return nil, false
}

func findIface(usb string) string {
	nets, _ := filepath.Glob("/sys/class/net/*")
	for _, n := range nets {
		intf, err := filepath.EvalSymlinks(filepath.Join(n, "device"))
		if err == nil && filepath.Dir(intf) == usb {
			return filepath.Base(n)
		}
	}
	return ""
}

type port struct {
	f     *os.File
	buf   []byte
	dirty bool // 前のコマンドが時間切れ (遅れて届く応答が残っているかもしれない)
}

func openPort(path string) (*port, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	// ドングルが USB から消えている間に作って開くと、/dev に普通のファイルができてしまう。
	// O_CREATE は付けず、文字デバイスでなければ使わない
	if fi.Mode()&os.ModeCharDevice == 0 {
		return nil, fmt.Errorf("%s is not a character device", path)
	}
	f, err := os.OpenFile(path, os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, err
	}
	if err := lockPort(f, lockWait); err != nil {
		f.Close()
		return nil, err
	}
	if err := makeRaw(f); err != nil {
		f.Close()
		return nil, err
	}
	return &port{f: f}, nil
}

const lockWait = 10 * time.Second

// 口に排他の flock をかける (閉じると外れる)。別の lte が使っていれば、最大 wait まで待つ。
// f.Fd() は口をブロッキングに戻して読み取りの期限が効かなくなるので、SyscallConn で fd を借りる
func lockPort(f *os.File, wait time.Duration) error {
	rc, err := f.SyscallConn()
	if err != nil {
		return err
	}
	deadline := time.Now().Add(wait)
	for {
		var e error
		if err := rc.Control(func(fd uintptr) { e = syscall.Flock(int(fd), syscall.LOCK_EX|syscall.LOCK_NB) }); err != nil {
			return err
		}
		if e == nil {
			return nil
		}
		if !errors.Is(e, syscall.EWOULDBLOCK) {
			return e
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the AT port %s is busy: another lte has been using it for %s", f.Name(), wait)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (p *port) close() { p.f.Close() }

// 端末の加工 (エコー・行の編集・改行の変換) をすべて止める
func makeRaw(f *os.File) error {
	rc, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var e error
	err = rc.Control(func(fd uintptr) {
		var t syscall.Termios
		if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, uintptr(syscall.TCGETS), uintptr(unsafe.Pointer(&t))); errno != 0 {
			e = errno
			return
		}
		t.Iflag &^= syscall.IGNBRK | syscall.BRKINT | syscall.PARMRK | syscall.ISTRIP | syscall.INLCR | syscall.IGNCR | syscall.ICRNL | syscall.IXON
		t.Oflag &^= syscall.OPOST
		t.Lflag &^= syscall.ECHO | syscall.ECHONL | syscall.ICANON | syscall.ISIG | syscall.IEXTEN
		t.Cflag &^= syscall.CSIZE | syscall.PARENB
		t.Cflag |= syscall.CS8 | syscall.CREAD | syscall.CLOCAL
		t.Cc[syscall.VMIN], t.Cc[syscall.VTIME] = 1, 0
		if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, uintptr(syscall.TCSETS), uintptr(unsafe.Pointer(&t))); errno != 0 {
			e = errno
		}
	})
	if err != nil {
		return err
	}
	return e
}

// 届いているものを捨てる (遅れて届いた応答や、勝手に届く通知)
func (p *port) drain() {
	p.buf = p.buf[:0]
	tmp := make([]byte, 512)
	for {
		p.f.SetReadDeadline(time.Now().Add(30 * time.Millisecond))
		if n, err := p.f.Read(tmp); n == 0 || err != nil {
			return
		}
	}
}

// AT コマンドを 1 つ打ち、最後の結果 (OK / ERROR / +CME ERROR) までの行を返す。
// OK は返す行に含めない。ERROR のときは、その行も含めてエラーと一緒に返す
func (p *port) cmd(c string, timeout time.Duration) ([]string, error) {
	if p.dirty {
		p.drain()
		p.dirty = false
	}
	if _, err := p.f.Write([]byte(c + "\r")); err != nil {
		return nil, err
	}
	var lines []string
	deadline := time.Now().Add(timeout)
	tmp := make([]byte, 512)
	for {
		for {
			i := bytes.IndexAny(p.buf, "\r\n")
			if i < 0 {
				break
			}
			line := strings.TrimSpace(string(p.buf[:i]))
			p.buf = p.buf[i+1:]
			if line == "" || line == c { // 空行と、エコー (ATE0 の前)
				continue
			}
			switch {
			case line == "OK":
				return lines, nil
			case line == "ERROR", strings.HasPrefix(line, "+CME ERROR"), strings.HasPrefix(line, "+CMS ERROR"):
				return append(lines, line), fmt.Errorf("%s: %s", c, line)
			}
			lines = append(lines, line)
		}
		p.f.SetReadDeadline(deadline)
		n, err := p.f.Read(tmp)
		p.buf = append(p.buf, tmp[:n]...)
		if err != nil {
			if errors.Is(err, os.ErrDeadlineExceeded) {
				p.dirty = true
				return lines, fmt.Errorf("%s: no answer in %s", c, timeout)
			}
			return lines, err
		}
	}
}
