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

// このボードのドライバ (cdc_acm / option と cdc_ether) で使えるようにするための、ドングルの設定 1 つ。
// 出荷時の状態から直す (lte set が直し、lte status が済んでいるかを出す)
type prep struct {
	Name   string // 表示用
	Query  string // 今の値を読む AT コマンド
	Prefix string // 応答の見出し
	Want   string // 見出しのあとの、あるべき値
	Set    string // あるべき値にする AT コマンド
	Reenum bool   // 書いた直後にモジュールが USB から消えて出直す (再起動を兼ねる)
}

// 知っているドングル
type dongle struct {
	VID, PID string
	Name     string
	ATIf     string // AT の口の bInterfaceNumber
	ICCID    string // SIM の番号を読む AT コマンドと、その応答の見出し
	ICCIDKey string
	Reset    string // モジュールの再起動
	Dialect  string // APN と認証の書き方: "3gpp" (+CGDCONT / +CGAUTH) か "quectel" (+QICSGP)
	Prep     []prep
}

var dongles = []dongle{
	{
		// AT の口は cdc_acm の ttyACM (インターフェース 02。04 は診断のバイナリ)。ネットの口 (ECM) は 00
		VID: "05c6", PID: "9330", Name: "SIMCom SIM7672G", ATIf: "02",
		ICCID: "AT+CICCID", ICCIDKey: "+ICCID", Reset: "AT+CRESET", Dialect: "3gpp",
		Prep: []prep{
			// 出荷時は 1。1 のままだと、LTE の IP は付くのにボードからの通信が通らない
			{"auto connect", "AT+DIALMODE?", "+DIALMODE", "0", "AT+DIALMODE=0", false},
			// 出荷時は 0 (RNDIS)。カーネルに rndis_host が無いので ECM (cdc_ether) にする。書くとすぐ出直す
			{"USB network ECM", "AT$MYCONFIG?", "$MYCONFIG", `"usbnetmode",1`, `AT$MYCONFIG="usbnetmode",1`, true},
		},
	},
	{
		// SORACOM Onyx。AT の口は option の ttyUSB (インターフェース 02)、ECM のネットの口は 04。
		// ECM ならモジュールが自分でつなぐ。APN と認証は AT+QICSGP で書く (Onyx で認証を書くのは実機で未確認)
		VID: "2c7c", PID: "0125", Name: "Quectel EG25-G (SORACOM Onyx)", ATIf: "02",
		ICCID: "AT+QCCID", ICCIDKey: "+QCCID", Reset: "AT+CFUN=1,1", Dialect: "quectel",
		Prep: []prep{
			// QMI (0) などなら ECM (1) にする。次の再起動 (AT+CFUN=1,1) で効く
			{"USB network ECM", `AT+QCFG="usbnet"`, "+QCFG", `"usbnet",1`, `AT+QCFG="usbnet",1`, false},
		},
	},
}

// --port で口を渡されたとき (知らないドングル) に使う、3GPP の共通のコマンドだけの扱い
var generic = dongle{Name: "(given with --port)", Reset: "AT+CFUN=1,1", Dialect: "3gpp"}

type found struct {
	Name   string
	USB    string // VID:PID
	AT     string // /dev/ttyACMn か /dev/ttyUSBn
	Iface  string // ECM のネットの口 (enu1 など)
	Dongle *dongle
}

func (f *found) profile() *dongle {
	if f.Dongle != nil {
		return f.Dongle
	}
	return &generic
}

func readSys(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// tty の USB のインターフェース。cdc_acm の ttyACM は device がインターフェースそのもの、
// option の ttyUSB は device が USB シリアルの口で、その 1 つ上がインターフェース
func usbInterface(tty string) (string, bool) {
	p, err := filepath.EvalSymlinks(filepath.Join(tty, "device"))
	if err != nil {
		return "", false
	}
	for i := 0; i < 3; i++ {
		if _, err := os.Stat(filepath.Join(p, "bInterfaceNumber")); err == nil {
			return p, true
		}
		p = filepath.Dir(p)
	}
	return "", false
}

// sysfs から、知っているドングルの AT の口と、同じ USB の機器のネットの口を探す
func findDongle() (*found, bool) {
	acm, _ := filepath.Glob("/sys/class/tty/ttyACM*")
	usbs, _ := filepath.Glob("/sys/class/tty/ttyUSB*")
	for _, t := range append(acm, usbs...) {
		intf, ok := usbInterface(t)
		if !ok {
			continue
		}
		usb := filepath.Dir(intf)
		vid, pid := readSys(filepath.Join(usb, "idVendor")), readSys(filepath.Join(usb, "idProduct"))
		num := readSys(filepath.Join(intf, "bInterfaceNumber"))
		for i := range dongles {
			d := &dongles[i]
			if d.VID == vid && d.PID == pid && d.ATIf == num {
				return &found{Name: d.Name, USB: vid + ":" + pid, AT: "/dev/" + filepath.Base(t), Iface: findIface(usb), Dongle: d}, true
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
