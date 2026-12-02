package main

// 状態の読み取り。APN と認証はモジュールの中 (CID 1) に残る。LTE では APN を網への登録 (attach) のときに
// 一緒に送るので、APN か認証が違うと、データ通信どころか登録ごと拒否される (+CEREG の stat 3、+CEER は ESM_FAILURE)

import (
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"
)

type settings struct {
	APN  string `json:"apn"`
	IP   string `json:"ip"`   // IPv4v6 / IPv4 / IPv6
	Auth string `json:"auth"` // None / PAP / CHAP
	User string `json:"user"`
	Pass string `json:"pass"`
}

type atLine struct {
	Cmd  string   `json:"cmd"`
	Resp []string `json:"resp"`
	Err  string   `json:"err,omitempty"`
}

type setupItem struct {
	Name string `json:"name"`
	OK   bool   `json:"ok"`
	Now  string `json:"now"` // 今の応答。空なら読めなかった (モジュールが起動の途中など)
}

type status struct {
	Present    bool        `json:"present"`    // ドングルの AT の口がある
	Generic    bool        `json:"generic"`    // --port で渡された、知らないドングル
	Restarting bool        `json:"restarting"` // lte set でモジュールを再起動してから間もない
	Answering  bool        `json:"answering"`  // AT に応答する
	Error      string      `json:"error,omitempty"`
	Dongle     string      `json:"dongle"`
	USB        string      `json:"usb"`
	Port       string      `json:"port"`
	Iface      string      `json:"iface"`
	IfaceAddrs []string    `json:"iface_addrs"`
	Model      string      `json:"model"`
	SIM        string      `json:"sim"` // +CPIN の値 (READY) か、そのエラー
	ICCID      string      `json:"iccid"`
	Reg        int         `json:"reg"` // +CEREG の stat。0 未登録 / 1 登録 (ホーム) / 2 探索中 / 3 拒否 / 4 不明 / 5 登録 (ローミング)。-1 読めない
	Oper       string      `json:"oper"`
	Act        string      `json:"act"`
	RSSI       int         `json:"rssi"` // +CSQ。99 は不明
	DBM        int         `json:"dbm"`
	Addrs      []string    `json:"addrs"` // データ通信 (CID 1) の IP
	Cause      string      `json:"cause"` // +CEER (最後の理由が残り続けるので、拒否のときだけ意味がある)
	Settings   *settings   `json:"settings"`
	Setup      []setupItem `json:"setup"`       // このボードで使うための下ごしらえ (ECM・自動接続)
	SetupOK    bool        `json:"setup_ok"`    // 下ごしらえが全部済んでいる
	SetupKnown bool        `json:"setup_known"` // 下ごしらえを全部読めた (false なら起動の途中などで分からない)
	Connected  bool        `json:"connected"`
	Raw        []atLine    `json:"raw"`
}

var (
	ipFromAT = map[string]string{"IPV4V6": "IPv4v6", "IP": "IPv4", "IPV6": "IPv6"}
	authName = map[string]string{"0": "None", "1": "PAP", "2": "CHAP"}
	actName  = map[string]string{"0": "GSM", "2": "UMTS", "7": "LTE", "9": "LTE (NB-IoT)"}
	regState = map[int]string{0: "not-registered", 1: "registered-home", 2: "searching", 3: "denied", 4: "unknown", 5: "registered-roaming"}
)

func (st *status) registered() bool { return st.Reg == 1 || st.Reg == 5 }

// ボードから LTE で通信できる: 登録されてデータ通信の IP があり、下ごしらえが済み、ボードのネットの口に
// IPv4 のアドレスが付いている (RNDIS のままだと、モジュールは IP を持っていてもボードからは使えない)。
// --port の知らないドングルは、ネットの口が分からないので、そこは見ない
func (st *status) connected() bool {
	if !st.registered() || len(st.Addrs) == 0 || !st.SetupOK {
		return false
	}
	if st.Generic {
		return true
	}
	for _, a := range st.IfaceAddrs {
		if strings.Contains(a, ".") {
			return true
		}
	}
	return false
}

// lte set でモジュールを再起動した時刻の印 (tmpfs)。再起動のあいだ、口が消えても「再起動中」と分かるように
const resetMark = "/run/lte/reset"

func markReset() {
	os.MkdirAll("/run/lte", 0o755)
	os.WriteFile(resetMark, nil, 0o644)
	now := time.Now()
	os.Chtimes(resetMark, now, now)
}

func recentlyReset() bool {
	fi, err := os.Stat(resetMark)
	return err == nil && time.Since(fi.ModTime()) < 90*time.Second
}

// 引用符を考えて , で分ける ("a,b",1 → [a,b 1])
func fields(s string) []string {
	var out []string
	var cur strings.Builder
	q := false
	for _, r := range s {
		switch {
		case r == '"':
			q = !q
		case r == ',' && !q:
			out = append(out, strings.TrimSpace(cur.String()))
			cur.Reset()
		default:
			cur.WriteRune(r)
		}
	}
	return append(out, strings.TrimSpace(cur.String()))
}

// "+CEREG: 0,1" のような行から、見出しのあとの値を取る
func value(lines []string, prefix string) (string, bool) {
	for _, l := range lines {
		if strings.HasPrefix(l, prefix+":") {
			return strings.TrimSpace(strings.TrimPrefix(l, prefix+":")), true
		}
	}
	return "", false
}

// +CGPADDR の IPv6 は 10 進の 16 個 (32.1.2.104...) で来るので、ふつうの書き方に直す
func addr(s string) string {
	parts := strings.Split(s, ".")
	if len(parts) != 16 {
		return s
	}
	b := make(net.IP, 16)
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || n > 255 {
			return s
		}
		b[i] = byte(n)
	}
	return b.String()
}

func ifaceAddrs(name string) []string {
	if name == "" {
		return nil
	}
	ifc, err := net.InterfaceByName(name)
	if err != nil {
		return nil
	}
	as, _ := ifc.Addrs()
	var out []string
	for _, a := range as {
		out = append(out, a.String())
	}
	return out
}

// 下ごしらえの 1 つが済んでいるか (応答の見出しのあとが、あるべき値か)
func prepOK(pr prep, record func(string) []string) (bool, string) {
	v, ok := value(record(pr.Query), pr.Prefix)
	if !ok {
		return false, ""
	}
	return v == pr.Want, v
}

// CID 1 の APN と認証を読む
func readSettings(dialect string, record func(string) []string) *settings {
	if dialect == "quectel" {
		return readSettingsQuectel(record)
	}
	return readSettings3GPP(record)
}

var (
	qType     = map[string]string{"1": "IPv4", "2": "IPv6", "3": "IPv4v6"}
	qAuthName = map[string]string{"0": "None", "1": "PAP", "2": "CHAP", "3": "PAP or CHAP"}
)

// +QICSGP: <type>,"<APN>","<user>","<pass>",<auth>  (type は 1 IPv4 / 2 IPv6 / 3 IPv4v6)
func readSettingsQuectel(record func(string) []string) *settings {
	v, ok := value(record("AT+QICSGP=1"), "+QICSGP")
	if !ok {
		return nil
	}
	f := fields(v)
	if len(f) < 5 {
		return nil
	}
	st := &settings{APN: f[1], IP: qType[f[0]], Auth: qAuthName[f[4]], User: f[2], Pass: f[3]}
	if st.IP == "" {
		st.IP = f[0]
	}
	if st.Auth == "" {
		st.Auth = f[4]
	}
	return st
}

func readSettings3GPP(record func(string) []string) *settings {
	var st *settings
	for _, l := range record("AT+CGDCONT?") {
		v, ok := value([]string{l}, "+CGDCONT")
		if !ok {
			continue
		}
		f := fields(v)
		if len(f) >= 3 && f[0] == "1" {
			ip := ipFromAT[f[1]]
			if ip == "" {
				ip = f[1]
			}
			st = &settings{APN: f[2], IP: ip, Auth: "None"}
		}
	}
	if st == nil {
		return nil
	}
	for _, l := range record("AT+CGAUTH?") {
		v, ok := value([]string{l}, "+CGAUTH")
		if !ok {
			continue
		}
		f := fields(v)
		if len(f) >= 2 && f[0] == "1" {
			if n := authName[f[1]]; n != "" {
				st.Auth = n
			} else {
				st.Auth = f[1]
			}
			if len(f) >= 4 {
				st.User, st.Pass = f[2], f[3]
			}
		}
	}
	return st
}

// ドングルを探し、AT で状態と設定を読む
func gather(f *found, ok bool) *status {
	st := &status{Reg: -1, RSSI: 99, Restarting: recentlyReset()}
	if !ok {
		return st
	}
	d := f.profile()
	st.Present, st.Generic, st.Dongle, st.USB, st.Port, st.Iface = true, f.Dongle == nil, f.Name, f.USB, f.AT, f.Iface
	st.IfaceAddrs = ifaceAddrs(f.Iface)
	p, err := openPort(f.AT)
	if err != nil {
		st.Error = err.Error()
		return st
	}
	defer p.close()
	if _, err := p.cmd("ATE0", 2*time.Second); err != nil { // 再起動の直後は、口はあっても応答しない
		st.Error = err.Error()
		return st
	}
	st.Answering = true
	record := func(c string) []string {
		lines, err := p.cmd(c, 3*time.Second)
		a := atLine{Cmd: c, Resp: lines}
		if err != nil {
			a.Err = err.Error()
		}
		st.Raw = append(st.Raw, a)
		return lines
	}

	if v, ok := value(record("AT+CPIN?"), "+CPIN"); ok {
		st.SIM = v
	} else if r := st.Raw[len(st.Raw)-1]; r.Err != "" {
		st.SIM = strings.TrimPrefix(r.Err, "AT+CPIN?: ")
	}
	if d.ICCID != "" {
		v, _ := value(record(d.ICCID), d.ICCIDKey)
		st.ICCID = strings.TrimRight(v, "Ff") // Quectel は 19 桁の末尾に埋め草の F を付ける
	}
	if v, ok := value(record("AT+CEREG?"), "+CEREG"); ok {
		if f := fields(v); len(f) >= 2 {
			if n, err := strconv.Atoi(f[1]); err == nil {
				st.Reg = n
			}
		}
	}
	if v, ok := value(record("AT+COPS?"), "+COPS"); ok {
		if f := fields(v); len(f) >= 4 {
			st.Oper = f[2]
			if st.Act = actName[f[3]]; st.Act == "" {
				st.Act = "AcT " + f[3]
			}
		}
	}
	if v, ok := value(record("AT+CSQ"), "+CSQ"); ok {
		if f := fields(v); len(f) >= 1 {
			if n, err := strconv.Atoi(f[0]); err == nil {
				st.RSSI = n
				if n >= 0 && n <= 31 {
					st.DBM = -113 + 2*n
				}
			}
		}
	}
	if v, ok := value(record("AT+CGPADDR=1"), "+CGPADDR"); ok {
		// SIMCom は 1,v4,v6、Quectel は 1,"v4,v6" (引用符の中に並べる) と返す
		for _, f := range fields(v)[1:] {
			for _, a := range strings.Split(f, ",") {
				if a = strings.TrimSpace(a); a != "" && strings.Trim(a, "0.") != "" {
					st.Addrs = append(st.Addrs, addr(a))
				}
			}
		}
	}
	st.Cause, _ = value(record("AT+CEER"), "+CEER")
	st.Settings = readSettings(d.Dialect, record)
	st.SetupOK, st.SetupKnown = true, true
	for _, pr := range d.Prep {
		ok, now := prepOK(pr, record)
		st.Setup = append(st.Setup, setupItem{Name: pr.Name, OK: ok, Now: now})
		st.SetupOK = st.SetupOK && ok
		st.SetupKnown = st.SetupKnown && now != ""
	}
	if m := record("AT+CGMM"); len(m) > 0 {
		st.Model = m[0]
	}
	st.Connected = st.connected()
	return st
}

// KEY=VALUE で出す (ab status と同じ形。値の無いものも鍵は出す)
func printKV(st *status) {
	b := func(x bool) int {
		if x {
			return 1
		}
		return 0
	}
	c := st.Settings
	if c == nil {
		c = &settings{}
	}
	var missing []string
	for _, s := range st.Setup {
		switch {
		case s.Now == "":
			missing = append(missing, s.Name+" (unknown)")
		case !s.OK:
			missing = append(missing, s.Name)
		}
	}
	kv := [][2]any{
		{"LTE_PRESENT", b(st.Present)},
		{"LTE_RESTARTING", b(st.Restarting)},
		{"LTE_ANSWERING", b(st.Answering)},
		{"LTE_ERROR", st.Error},
		{"LTE_DONGLE", st.Dongle},
		{"LTE_USB", st.USB},
		{"LTE_MODEL", st.Model},
		{"LTE_AT_PORT", st.Port},
		{"LTE_IFACE", st.Iface},
		{"LTE_IFACE_ADDRS", strings.Join(st.IfaceAddrs, " ")},
		{"LTE_SIM", st.SIM},
		{"LTE_ICCID", st.ICCID},
		{"LTE_REG", st.Reg},
		{"LTE_REG_STATE", regState[st.Reg]},
		{"LTE_OPER", st.Oper},
		{"LTE_ACT", st.Act},
		{"LTE_RSSI", st.RSSI},
		{"LTE_DBM", st.DBM},
		{"LTE_ADDRS", strings.Join(st.Addrs, " ")},
		{"LTE_SETUP_OK", b(st.Present && st.Answering && st.SetupOK)},
		{"LTE_SETUP_MISSING", strings.Join(missing, ",")},
		{"LTE_CONNECTED", b(st.Connected)},
		{"LTE_CAUSE", st.Cause},
		{"LTE_APN", c.APN},
		{"LTE_IP_TYPE", c.IP},
		{"LTE_AUTH", c.Auth},
		{"LTE_USER", c.User},
		{"LTE_PASS", c.Pass},
	}
	for _, x := range kv {
		fmt.Printf("%s=%v\n", x[0], x[1])
	}
}
