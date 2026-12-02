// lte — LTE のドングルの状態を見て、APN を設定するコマンド。
//
//	lte status [--json]     状態と、ドングルに入っている APN と認証 (KEY=VALUE。--json は kmm-console 向け)
//	lte set --apn APN [--ip ipv4v6|ipv4|ipv6] [--auth none|pap|chap] [--user USER] [--pass PASS]
//	        [--force] [--wait [--timeout 2m]]
//	                        APN と認証をドングルに書き、読み戻して確かめてから、モジュールを再起動する。
//	                        IP の種類の既定は ipv4v6、認証の既定は none。同じ値が入っていれば何もしない
//	                        (--force で書き直す)。--wait で、登録されて IP が付くか、拒否されるまで経過を出す
//	lte at 'AT+...'         AT コマンドを 1 つ打って返事を出す (調べもの用)
//
// どのサブコマンドの前にも --port /dev/ttyACMn で AT の口を指定できる (ふだんは、知っているドングルを
// sysfs で USB の VID:PID とインターフェースの番号から探す。ttyACM の番号は挿す順でずれるので)。
//
// APN と認証はドングル (モジュール) の中に残る (ボードや SIM ではない)。同時に AT を打たないよう、
// 口を使う間は flock をかける (kmm-console の画面もこのコマンドを呼ぶ)。
//
// 終了コード: 0 成功 / 1 失敗 (set --wait では、拒否と時間切れも) / 2 使い方の誤り
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"
)

var portFlag string

func find() (*found, bool) {
	if portFlag != "" {
		if _, err := os.Stat(portFlag); err != nil {
			return nil, false
		}
		return &found{Name: "(given with --port)", AT: portFlag}, true
	}
	return findDongle()
}

func fail(err error) int {
	fmt.Fprintln(os.Stderr, "lte:", err)
	return 1
}

func usage() int {
	fmt.Fprint(os.Stderr, `usage:
  lte [--port PATH] status [--json]
  lte [--port PATH] set --apn APN [--ip ipv4v6|ipv4|ipv6] [--auth none|pap|chap]
                        [--user USER] [--pass PASS] [--force] [--wait [--timeout 2m]]
  lte [--port PATH] at 'AT+...'
`)
	return 2
}

func printJSON(v any) {
	e := json.NewEncoder(os.Stdout)
	e.SetIndent("", " ")
	e.Encode(v)
}

func cmdStatus(args []string) int {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print JSON (for kmm-console)")
	if fs.Parse(args) != nil || fs.NArg() > 0 {
		return usage()
	}
	st := gather(find())
	if *asJSON {
		printJSON(st)
	} else {
		printKV(st)
	}
	return 0
}

func cmdSet(args []string) int {
	fs := flag.NewFlagSet("set", flag.ContinueOnError)
	fs.String("apn", "", "APN")
	fs.String("ip", "", "IP type: ipv4v6 (default), ipv4 or ipv6")
	fs.String("auth", "", "authentication: none (default), pap or chap")
	fs.String("user", "", "user name (with pap / chap)")
	fs.String("pass", "", "password (with pap / chap)")
	force := fs.Bool("force", false, "write and restart even if the dongle already has these settings")
	wait := fs.Bool("wait", false, "after restarting, show the progress until registered with an address, or denied")
	timeout := fs.Duration("timeout", 2*time.Minute, "how long --wait waits")
	if fs.Parse(args) != nil || fs.NArg() > 0 {
		return usage()
	}
	in := settings{IP: "IPv4v6", Auth: "None"}
	// 指定したものだけ、既定の値を上書きする
	fs.Visit(func(fl *flag.Flag) {
		v := fl.Value.String()
		switch fl.Name {
		case "apn":
			in.APN = v
		case "ip":
			in.IP = v
		case "auth":
			in.Auth = v
		case "user":
			in.User = v
		case "pass":
			in.Pass = v
		}
	})
	if in.APN == "" {
		return fail(errors.New("give --apn"))
	}
	f, ok := find()
	if !ok {
		return fail(errors.New("the LTE dongle is not connected"))
	}
	say := func(s string) { fmt.Println(s) }
	changed, err := apply(f, &in, *force, say)
	if err != nil {
		return fail(err)
	}
	if !*wait || !changed {
		return 0
	}
	return waitResult(*timeout, say)
}

// 再起動のあと、状態が変わるたびに 1 行出す。登録されて IP が付けば 0、拒否か時間切れなら 1
func waitResult(timeout time.Duration, say func(string)) int {
	t0 := time.Now()
	last := ""
	for time.Since(t0) < timeout {
		time.Sleep(time.Second)
		st := gather(find())
		var line string
		switch {
		case !st.Present:
			line = "The modem dropped off USB (restarting)"
		case !st.Answering:
			line = "The AT port is back, waiting for the modem"
		case st.connected():
			line = fmt.Sprintf("Connected: %s, address %s", regState[st.Reg], st.Addrs[0])
		case st.Reg == 3:
			line = fmt.Sprintf("Registration: denied (%s)", st.Cause)
		default:
			line = "Registration: " + regState[st.Reg]
		}
		if line != last {
			say(fmt.Sprintf("+%.0fs %s", time.Since(t0).Seconds(), line))
			last = line
		}
		if st.Present && st.Answering && st.connected() {
			return 0
		}
		if st.Present && st.Answering && st.Reg == 3 {
			return fail(errors.New("denied by the network: usually the APN or the authentication is wrong for this SIM (or the SIM is not active)"))
		}
	}
	return fail(fmt.Errorf("not connected in %s", timeout))
}

func cmdAT(args []string) int {
	fs := flag.NewFlagSet("at", flag.ContinueOnError)
	timeout := fs.Duration("timeout", 5*time.Second, "how long to wait for the answer")
	if fs.Parse(args) != nil || fs.NArg() != 1 {
		return usage()
	}
	c := fs.Arg(0)
	if !strings.HasPrefix(strings.ToUpper(c), "AT") || strings.ContainsAny(c, "\r\n") {
		return fail(fmt.Errorf("%q is not one AT command", c))
	}
	f, ok := find()
	if !ok {
		return fail(errors.New("the LTE dongle is not connected"))
	}
	p, err := openPort(f.AT)
	if err != nil {
		return fail(err)
	}
	defer p.close()
	lines, err := p.cmd(c, *timeout)
	for _, l := range lines {
		fmt.Println(l)
	}
	if err != nil {
		if len(lines) == 0 || !strings.Contains(err.Error(), lines[len(lines)-1]) {
			fmt.Fprintln(os.Stderr, "lte:", err)
		}
		return 1
	}
	fmt.Println("OK")
	return 0
}

func main() {
	top := flag.NewFlagSet("lte", flag.ContinueOnError)
	top.StringVar(&portFlag, "port", "", "AT port of the LTE dongle (default: find a known dongle)")
	top.Usage = func() { usage() }
	if top.Parse(os.Args[1:]) != nil || top.NArg() == 0 {
		os.Exit(usage())
	}
	args := top.Args()
	cmds := map[string]func([]string) int{"status": cmdStatus, "set": cmdSet, "at": cmdAT}
	run, ok := cmds[args[0]]
	if !ok {
		os.Exit(usage())
	}
	os.Exit(run(args[1:]))
}
