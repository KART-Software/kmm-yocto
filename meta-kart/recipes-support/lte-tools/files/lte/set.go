package main

// APN と認証の書き込み

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

var (
	ipToAT   = map[string]string{"IPv4v6": "IPV4V6", "IPv4": "IP", "IPv6": "IPV6"}
	authToAT = map[string]string{"None": "0", "PAP": "1", "CHAP": "2"}

	// AT の引用符の中に入れる値なので、" と \ と制御文字は通さない (別のコマンドを紛れ込ませられないように)
	reAPN  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]{0,99}$`)
	reCred = regexp.MustCompile(`^[\x20\x21\x23-\x5b\x5d-\x7e]{0,64}$`)
)

// ipv4v6 / IPv4V6 などを決まった書き方 (IPv4v6) に直す。知らない値はそのまま返す
func canon(v string, names map[string]string) string {
	for k := range names {
		if strings.EqualFold(k, v) {
			return k
		}
	}
	return v
}

// 入れた値を確かめ、AT コマンドに直す
func (in *settings) commands() ([]string, error) {
	in.APN = strings.TrimSpace(in.APN)
	in.IP, in.Auth = canon(in.IP, ipToAT), canon(in.Auth, authToAT)
	if !reAPN.MatchString(in.APN) {
		return nil, fmt.Errorf("APN %q: use letters, digits, '.' and '-' only (up to 100 characters)", in.APN)
	}
	ip, ok := ipToAT[in.IP]
	if !ok {
		return nil, fmt.Errorf("IP type %q: choose ipv4v6, ipv4 or ipv6", in.IP)
	}
	auth, ok := authToAT[in.Auth]
	if !ok {
		return nil, fmt.Errorf("authentication %q: choose none, pap or chap", in.Auth)
	}
	if in.Auth == "None" {
		in.User, in.Pass = "", ""
	}
	if !reCred.MatchString(in.User) || !reCred.MatchString(in.Pass) {
		return nil, fmt.Errorf(`user and password: printable ASCII only, without " and \ (up to 64 characters)`)
	}
	return []string{
		fmt.Sprintf(`AT+CGDCONT=1,"%s","%s"`, ip, in.APN),
		fmt.Sprintf(`AT+CGAUTH=1,%s,"%s","%s"`, auth, in.User, in.Pass),
	}, nil
}

func (in *settings) describe() string {
	d := fmt.Sprintf("APN %s, %s, %s", in.APN, in.IP, in.Auth)
	if in.Auth != "None" {
		d += ", user " + in.User
	}
	return d
}

// 認証が None ならユーザー名とパスワードは比べない
func same(a, b *settings) bool {
	if a == nil || b == nil {
		return false
	}
	if a.APN != b.APN || a.IP != b.IP || a.Auth != b.Auth {
		return false
	}
	return a.Auth == "None" || (a.User == b.User && a.Pass == b.Pass)
}

// APN と認証を書いて、読み戻して確かめてから、モジュールを再起動する。
// 進み具合は 1 行ずつ say に渡す。changed が false なら、同じ値が入っていたので何もしていない
func apply(f *found, in *settings, force bool, say func(string)) (changed bool, err error) {
	cmds, err := in.commands()
	if err != nil {
		return false, err
	}
	p, err := openPort(f.AT)
	if err != nil {
		return false, err
	}
	defer p.close()
	if _, err := p.cmd("ATE0", 2*time.Second); err != nil {
		return false, fmt.Errorf("the modem does not answer: %v", err)
	}
	read := func(c string) []string { l, _ := p.cmd(c, 3*time.Second); return l }
	if cur := readSettings(read); same(cur, in) && !force {
		say("Nothing to change: the dongle already has " + in.describe())
		return false, nil
	}
	for _, c := range cmds {
		if _, err := p.cmd(c, 5*time.Second); err != nil {
			return false, fmt.Errorf("the modem refused the setting: %v", err)
		}
	}
	say("Wrote: " + in.describe())
	if got := readSettings(read); !same(got, in) || got.User != in.User || got.Pass != in.Pass {
		return true, fmt.Errorf("the modem does not show the new settings (read back: %+v); the modem was not restarted", got)
	}
	say("Read back: the modem has the new settings")
	markReset()
	// 再起動で USB から一度消えるので、OK が返らなくてもかまわない
	p.cmd("AT+CRESET", 3*time.Second)
	say("Restarting the modem (AT+CRESET)")
	return true, nil
}
