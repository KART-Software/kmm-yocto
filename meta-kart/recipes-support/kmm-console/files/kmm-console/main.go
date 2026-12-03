// kmm-console — kmm (この ECU) をブラウザから見て設定する小さなサーバー。
//
// 画面は 2 ページ。中身の操作はすべて機体のコマンドに任せ、このプログラムは画面と、コマンドの
// 呼び出しと、更新のファイルの受け渡しだけをする。
//
//	Update (index.html)  Linux・M コア・SPL の A/B。ab コマンドを呼ぶ (ab.go)
//	LTE (lte.html)       LTE のドングルの状態と APN。lte コマンドを呼ぶ
//	                     (lte status --json、lte set --apn ...: 下ごしらえ・書き込み・読み戻し・再起動)
//
// LTE がつながったかどうかは、画面が状態を見て確かめる。
// systemd のソケット起動 (LISTEN_FDS) なら渡された口で、そうでなければ -listen で待ち受ける。
// しばらく使われなければ自分で終わる。
package main

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const version = "1"

//go:embed web
var webFS embed.FS

var (
	flagListen = flag.String("listen", "", "address to listen on (e.g. 100.64.0.1:8080); not needed when started from the systemd socket")
	flagIdle   = flag.Duration("idle", 10*time.Minute, "exit after this long without requests (0: never)")
	flagLTE    = flag.String("lte", "/usr/sbin/lte", "the lte command")
)

type server struct {
	op       sync.Mutex // 書き込み・確定・戻す (A/B も LTE も) は同時に 1 つだけ
	opBusy   atomic.Bool
	cur      atomic.Pointer[job] // A/B の今の (最後の) 操作の進み具合
	statusMu sync.Mutex          // lte status は 1 度に 1 つだけ起動する (画面が何枚あっても)
	cacheMu  sync.Mutex
	cache    []byte
	cacheAt  time.Time
	busy     atomic.Int32
	lastUse  atomic.Int64
}

func (s *server) touch() { s.lastUse.Store(time.Now().UnixNano()) }

// lte を固定の引数で呼ぶ (シェルは通さない)。標準出力と、失敗したときの理由を返す
func runLTE(timeout time.Duration, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, *flagLTE, args...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	if err != nil {
		msg := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(errb.String()), "lte: "))
		if ctx.Err() != nil {
			msg = "lte did not finish in " + timeout.String()
		} else if msg == "" {
			msg = err.Error()
		}
		return out.String(), errors.New(msg)
	}
	return out.String(), nil
}

func hostname() string {
	h, _ := os.Hostname()
	return h
}

// lte status --json に、機体の名前とこのサーバーの版を足して返す。
// 開いている画面が何枚あっても、lte status はおよそ 1 秒に 1 回まで
func (s *server) status(w http.ResponseWriter, r *http.Request) {
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	s.cacheMu.Lock()
	b, at := s.cache, s.cacheAt
	s.cacheMu.Unlock()
	if b == nil || time.Since(at) > time.Second {
		out, err := runLTE(20*time.Second, "status", "--json")
		st := map[string]any{}
		if err == nil {
			err = json.Unmarshal([]byte(out), &st)
		}
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "message": "lte status: " + err.Error()})
			return
		}
		st["host"], st["server"] = hostname(), "kmm-console "+version
		b, _ = json.Marshal(st)
		s.cacheMu.Lock()
		s.cache, s.cacheAt = b, time.Now()
		s.cacheMu.Unlock()
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(b)
}

func (s *server) dropCache() {
	s.cacheMu.Lock()
	s.cache = nil
	s.cacheMu.Unlock()
}

type settings struct {
	APN  string `json:"apn"`
	IP   string `json:"ip"`
	Auth string `json:"auth"`
	User string `json:"user"`
	Pass string `json:"pass"`
}

func (s *server) apply(w http.ResponseWriter, r *http.Request) {
	// 本文は最後まで読み切る (読み切ると、サーバーがブラウザの切断を見張り始め、r.Context() が切れるようになる)
	var in settings
	body, err := io.ReadAll(io.LimitReader(r.Body, 4096))
	if err == nil {
		err = json.Unmarshal(body, &in)
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "message": "Bad request: " + err.Error()})
		return
	}
	if !s.lockOp(w) {
		return
	}
	defer s.unlockOp()
	// 画面が待ちきれずにやめた要求は、あとから書かない (画面には失敗と出ているので)。
	// 止まっていたサーバーが動き出した直後は、切断にまだ気づいていないので少し待つ
	select {
	case <-r.Context().Done():
		log.Print("the browser gave up on this request; not writing")
		return
	case <-time.After(100 * time.Millisecond):
	}
	// 途中で止めると設定が半端に残るので、ブラウザが切れても lte は最後まで走らせる。
	// 入力の確かめは lte がする (引数で渡すのでシェルは通らない)
	out, err := runLTE(60*time.Second, "set", "--apn", in.APN, "--ip", in.IP, "--auth", in.Auth, "--user", in.User, "--pass", in.Pass)
	s.dropCache()
	lines := []string{}
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		if l != "" {
			lines = append(lines, l)
		}
	}
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "log": lines, "message": err.Error()})
		return
	}
	log.Printf("lte set: %s", strings.Join(lines, " / "))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "log": lines})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

// 操作 (POST) には独自の見出し X-KMM-Console を求める。ほかのサイトのページからの送信は、
// ブラウザがこの見出しを付ける前に CORS の問い合わせをし、このサーバーは許さないので届かない
func guard(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		if r.Header.Get("X-KMM-Console") != "1" {
			http.Error(w, "missing X-KMM-Console header", http.StatusForbidden)
			return
		}
		next(w, r)
	}
}

// Host の見出しが、この機体を指すものだけを受ける: IP アドレス、機体のホスト名、その Tailscale の名前
// (<ホスト名>.<tailnet>.ts.net)。ほかのサイトのページは、自分のドメインの DNS をこの機体の IP に
// 付け替えれば (DNS rebinding) 同じ出どころのふりをして X-KMM-Console を付けられるが、そのとき
// Host はそのサイトのドメインのままなので、ここで弾ける
func hostAllowed(hostport string) bool {
	h := hostport
	if hh, _, err := net.SplitHostPort(hostport); err == nil {
		h = hh
	}
	h = strings.ToLower(strings.TrimSuffix(strings.Trim(h, "[]"), "."))
	if h == "localhost" || net.ParseIP(h) != nil {
		return true
	}
	me := strings.ToLower(hostname())
	return me != "" && (h == me || (strings.HasPrefix(h, me+".") && strings.HasSuffix(h, ".ts.net")))
}

func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	sub, _ := fs.Sub(webFS, "web")
	static := http.FileServer(http.FS(sub))
	mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		static.ServeHTTP(w, r)
	}))
	mux.HandleFunc("/api/lte/status", s.status)
	mux.HandleFunc("/api/lte/apply", guard(s.apply))
	mux.HandleFunc("/api/ab/status", s.abStatus)
	mux.HandleFunc("/api/ab/job", s.abJob)
	mux.HandleFunc("/api/ab/linux/update", guard(s.update))
	mux.HandleFunc("/api/ab/linux/arm", guard(s.rebootingOp("arm", "linux", "try", "arm")))
	mux.HandleFunc("/api/ab/linux/commit", guard(s.commit))
	mux.HandleFunc("/api/ab/linux/rollback", guard(s.rebootingOp("rollback", "linux", "rollback")))
	mux.HandleFunc("/api/ab/mcore/update", guard(s.fileOp("mcore-update", 256<<10, nil,
		func(p string) []string { return []string{"mcore", "update", p, "--no-reboot"} }, "")))
	mux.HandleFunc("/api/ab/mcore/rollback", guard(s.rebootingOp("mcore-rollback", "mcore", "rollback")))
	mux.HandleFunc("/api/ab/spl/update", guard(s.fileOp("spl-update", 8<<20, checkSPL,
		func(p string) []string { return []string{"spl", "update", p, "--no-reboot"} }, *flagSPL)))
	mux.HandleFunc("/api/ab/spl/rollback", guard(s.plainOp("spl-rollback", *flagSPL, "spl", "rollback", "--no-reboot")))
	mux.HandleFunc("/api/ab/reboot", guard(s.reboot))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !hostAllowed(r.Host) {
			http.Error(w, "open this page by the device's IP address or its Tailscale name", http.StatusForbidden)
			return
		}
		s.touch()
		s.busy.Add(1)
		defer func() { s.busy.Add(-1); s.touch() }()
		mux.ServeHTTP(w, r)
	})
}

// systemd のソケット起動 (LISTEN_FDS) なら fd 3 を使う
func listener() (net.Listener, error) {
	if os.Getenv("LISTEN_PID") == strconv.Itoa(os.Getpid()) && os.Getenv("LISTEN_FDS") == "1" {
		return net.FileListener(os.NewFile(3, "systemd-socket"))
	}
	if *flagListen == "" {
		return nil, errors.New("not started from a systemd socket: give -listen")
	}
	return net.Listen("tcp", *flagListen)
}

func main() {
	flag.Parse()
	log.SetFlags(0)
	ln, err := listener()
	if err != nil {
		log.Fatal(err)
	}
	s := &server{}
	s.touch()
	if *flagIdle > 0 {
		go func() {
			for range time.Tick(15 * time.Second) {
				idle := time.Since(time.Unix(0, s.lastUse.Load()))
				if s.busy.Load() == 0 && idle > *flagIdle {
					log.Printf("idle for %s, exiting", idle.Round(time.Second))
					os.Exit(0)
				}
			}
		}()
	}
	srv := &http.Server{Handler: s.routes(), ReadHeaderTimeout: 30 * time.Second}
	log.Printf("kmm-console %s: listening on %s (ab: %s, lte: %s)", version, ln.Addr(), *flagAB, *flagLTE)
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}
