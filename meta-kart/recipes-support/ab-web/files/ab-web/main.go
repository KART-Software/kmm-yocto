// ab-web — 機体の A/B (ab コマンド) をブラウザから操作する小さなサーバー。
//
// systemd の ab-web.socket が Tailscale の口 (tailscale0) の 80 番で待ち受け、接続が来たら
// これを起動する。しばらく使われなければ自分で終わる (待ち受けはソケットが続ける)。
// 操作の中身はすべて ab に任せ、このプログラムは画面と、更新のファイルの受け渡しだけをする。
//
// Linux・M コア・SPL の 3 つの A/B を、それぞれ別に書き換えられる:
//
//	Linux   更新のファイル (.ota) を受け取りながら ab linux try begin / root / relabel / boot
//	M コア  ファーム (m7-fw.img) を /tmp に置いて ab mcore update (次の起動で 1 回試し、自動で確定)
//	SPL     imx-boot を /tmp に置いて ab spl update (今の A を B に退避して A に書く。次の起動から使う)
//
// Linux の更新のファイル (kmm-yocto の scripts/ota-pack.sh が作る) は tar で、次の順に並ぶ:
//
//	manifest.txt  FORMAT / MACHINE / VERSION / BOOT_SIZE / BOOT_SHA256 / ROOT_SIZE / ROOT_SHA256
//	boot.img.gz   BOOT の面の FAT イメージ。/tmp に展開して ab linux try boot へ渡す
//	root.img.gz   rootfs の面のイメージ。受け取りながら ab linux try root へ流し込む
//
// rootfs (1.5GB) は機体に置けないので、ブラウザから届くそばから空いている面へ書く。
// 書き込み先は動いていない側の面なので、途中で切れても動いている面は無事。
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"regexp"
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
	flagListen = flag.String("listen", "", "address to listen on (e.g. 127.0.0.1:8080); not needed when started from the systemd socket")
	flagIdle   = flag.Duration("idle", 10*time.Minute, "exit after this long without requests (0: never)")
	flagAB     = flag.String("ab", "/usr/sbin/ab", "the ab command")
	flagTmp    = flag.String("tmp", "/tmp", "where to keep the BOOT image while installing (tmpfs)")
	flagReady  = flag.String("ready", "/run/ab-web/ready", "marker for a written but untried slot (keep it on tmpfs)")
	flagSPL    = flag.String("spl-mark", "/run/ab-web/spl", "marker for an SPL rewritten after this boot (keep it on tmpfs)")
)

// ---------------------------------------------------------------- 操作の進み具合

type job struct {
	mu       sync.Mutex
	Kind     string    `json:"kind"`  // update-check / update-write / commit / rollback / arm
	Phase    string    `json:"phase"` // 画面に出す今の段階
	Received int64     `json:"received"`
	Total    int64     `json:"total"`
	Done     bool      `json:"done"`
	OK       bool      `json:"ok"`
	Message  string    `json:"message"`
	Log      []string  `json:"log"`
	Started  time.Time `json:"started"`
}

func (j *job) phase(s string) {
	j.mu.Lock()
	j.Phase = s
	j.Log = append(j.Log, s)
	j.mu.Unlock()
	log.Print(s)
}

func (j *job) logf(f string, a ...any) {
	s := fmt.Sprintf(f, a...)
	j.mu.Lock()
	j.Log = append(j.Log, s)
	j.mu.Unlock()
	log.Print(s)
}

func (j *job) finish(ok bool, msg string) {
	j.mu.Lock()
	j.Done, j.OK, j.Message = true, ok, msg
	j.Log = append(j.Log, msg)
	j.mu.Unlock()
	log.Print(msg)
}

func (j *job) snapshot() map[string]any {
	j.mu.Lock()
	defer j.mu.Unlock()
	return map[string]any{
		"kind": j.Kind, "phase": j.Phase, "received": atomic.LoadInt64(&j.Received), "total": j.Total,
		"done": j.Done, "ok": j.OK, "message": j.Message, "log": append([]string(nil), j.Log...),
		"started": j.Started,
	}
}

type server struct {
	op      sync.Mutex // 書き込み・確定・戻すは同時に 1 つだけ
	opBusy  atomic.Bool
	cur     atomic.Pointer[job]
	busy    atomic.Int32
	lastUse atomic.Int64
}

func (s *server) touch() { s.lastUse.Store(time.Now().UnixNano()) }

// 操作を 1 つだけ通す。実行中なら 409 を返して false
func (s *server) lockOp(w http.ResponseWriter) bool {
	if !s.op.TryLock() {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "message": "Another operation is running. Wait until it finishes"})
		return false
	}
	s.opBusy.Store(true)
	return true
}

func (s *server) unlockOp() {
	s.opBusy.Store(false)
	s.op.Unlock()
}

// ---------------------------------------------------------------- ab の呼び出し

// ab を固定の引数で呼び、出力 (標準出力と標準エラー) をまとめて返す
func runAB(stdin io.Reader, args ...string) (string, error) {
	cmd := exec.Command(*flagAB, args...)
	cmd.Stdin = stdin
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

var kvName = regexp.MustCompile(`^[A-Z0-9_]+$`)

// "名前=値" の行を map に。ほかの行は捨てる
func parseKV(s string) map[string]string {
	m := map[string]string{}
	for _, line := range strings.Split(s, "\n") {
		if k, v, ok := strings.Cut(line, "="); ok && kvName.MatchString(k) {
			m[k] = v
		}
	}
	return m
}

// ---------------------------------------------------------------- 状態

func readTrim(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func (s *server) status(w http.ResponseWriter, r *http.Request) {
	out, err := runAB(nil, "status")
	host, _ := os.Hostname()
	resp := map[string]any{
		"host":      host,
		"server":    version,
		"boot_id":   readTrim("/proc/sys/kernel/random/boot_id"),
		"uptime":    strings.Fields(readTrim("/proc/uptime") + " 0")[0],
		"buildinfo": readTrim("/etc/buildinfo"),
		"ab":        parseKV(out),
		"ab_raw":    out,
		"ready":     parseKV(readTrim(*flagReady)),
		"linux_try": parseKV(readTrim("/data/ab/linux-try")),
		"spl_mark":  parseKV(readTrim(*flagSPL)),
		"busy":      s.opBusy.Load(),
	}
	if err != nil {
		resp["ab_error"] = err.Error()
	}
	if j := s.cur.Load(); j != nil {
		resp["job"] = j.snapshot()
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *server) jobState(w http.ResponseWriter, r *http.Request) {
	if j := s.cur.Load(); j != nil {
		writeJSON(w, http.StatusOK, j.snapshot())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{})
}

// ---------------------------------------------------------------- 更新のファイル

type manifest struct {
	Machine, Version       string
	BootSize, RootSize     int64
	BootSHA256, RootSHA256 string
	Raw                    map[string]string
}

var hexSHA = regexp.MustCompile(`^[0-9a-f]{64}$`)

func parseManifest(r io.Reader) (*manifest, error) {
	b, err := io.ReadAll(io.LimitReader(r, 64<<10))
	if err != nil {
		return nil, err
	}
	kv := parseKV(string(b))
	if kv["FORMAT"] != "1" {
		return nil, fmt.Errorf("unknown update file format (FORMAT=%q)", kv["FORMAT"])
	}
	m := &manifest{Machine: kv["MACHINE"], Version: kv["VERSION"], BootSHA256: kv["BOOT_SHA256"],
		RootSHA256: kv["ROOT_SHA256"], Raw: kv}
	if m.BootSize, err = strconv.ParseInt(kv["BOOT_SIZE"], 10, 64); err != nil || m.BootSize <= 0 {
		return nil, fmt.Errorf("invalid BOOT_SIZE in the manifest")
	}
	if m.RootSize, err = strconv.ParseInt(kv["ROOT_SIZE"], 10, 64); err != nil || m.RootSize <= 0 {
		return nil, fmt.Errorf("invalid ROOT_SIZE in the manifest")
	}
	if !hexSHA.MatchString(m.BootSHA256) || !hexSHA.MatchString(m.RootSHA256) {
		return nil, fmt.Errorf("invalid sha256 in the manifest")
	}
	if m.Machine == "" {
		return nil, fmt.Errorf("no MACHINE in the manifest")
	}
	return m, nil
}

// 読んだバイト数を数える (進み具合の表示用)
type countingReader struct {
	r io.Reader
	n *int64
}

func (c countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	atomic.AddInt64(c.n, int64(n))
	return n, err
}

// gzip を展開しながら sha256 と大きさを確かめる。out が nil なら捨てる
func gunzipVerify(r io.Reader, out io.Writer, size int64, sum string) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("not gzip: %w", err)
	}
	h := sha256.New()
	w := io.Writer(h)
	if out != nil {
		w = io.MultiWriter(h, out)
	}
	n, err := io.Copy(w, io.LimitReader(gz, size+1))
	if err != nil {
		return fmt.Errorf("decompression failed: %w", err)
	}
	if n != size {
		return fmt.Errorf("content does not match the manifest (corrupted file or a different build: %d bytes, manifest says %d)", n, size)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != sum {
		return fmt.Errorf("content does not match the manifest (sha256 differs: the file is corrupted)")
	}
	return nil
}

func nextMember(tr *tar.Reader, want string) (*tar.Header, error) {
	hdr, err := tr.Next()
	if err != nil {
		return nil, fmt.Errorf("%s is missing (truncated update file?): %w", want, err)
	}
	if hdr.Name != want {
		return nil, fmt.Errorf("expected %s but found %s (wrong member order in the update file)", want, hdr.Name)
	}
	return hdr, nil
}

// POST /api/linux/update?mode=check|write — 本文が更新のファイルそのもの
func (s *server) update(w http.ResponseWriter, r *http.Request) {
	write := r.URL.Query().Get("mode") == "write"
	if !s.lockOp(w) {
		return
	}
	defer s.unlockOp()

	kind := "update-check"
	if write {
		kind = "update-write"
	}
	j := &job{Kind: kind, Total: r.ContentLength, Started: time.Now()}
	s.cur.Store(j)
	err := s.doUpdate(j, r.Body, write)
	if err != nil {
		j.finish(false, "Failed: "+err.Error())
		// 届かなかった残りを読み捨てると、ブラウザが失敗の返事を受け取れる
		io.Copy(io.Discard, io.LimitReader(r.Body, 8<<20))
		writeJSON(w, http.StatusOK, j.snapshot())
		return
	}
	writeJSON(w, http.StatusOK, j.snapshot())
}

func (s *server) doUpdate(j *job, body io.Reader, write bool) error {
	host, _ := os.Hostname()
	tr := tar.NewReader(countingReader{r: body, n: &j.Received})

	j.phase("Checking the manifest")
	if _, err := nextMember(tr, "manifest.txt"); err != nil {
		return err
	}
	m, err := parseManifest(tr)
	if err != nil {
		return err
	}
	j.logf("machine %s, version %s", m.Machine, m.Version)
	if m.Machine != host {
		return fmt.Errorf("this update is for %s, not for this device (%s)", m.Machine, host)
	}

	target := ""
	if write {
		os.Remove(*flagReady)
		out, err := runAB(nil, "linux", "try", "begin")
		if err != nil {
			return fmt.Errorf("cannot start writing: %s", out)
		}
		target = parseKV(out)["TARGET"]
		if target != "a" && target != "b" {
			return fmt.Errorf("cannot tell the target slot: %s", out)
		}
		j.logf("target slot: %s", strings.ToUpper(target))
	}

	// BOOT: メモリの上に展開して照合する (書くのは rootfs の後)
	j.phase("Receiving the BOOT image")
	if _, err := nextMember(tr, "boot.img.gz"); err != nil {
		return err
	}
	bootPath := ""
	var bootOut io.Writer
	if write {
		f, err := os.CreateTemp(*flagTmp, "ab-web-boot-*.img")
		if err != nil {
			return err
		}
		bootPath = f.Name()
		defer os.Remove(bootPath)
		defer f.Close()
		bootOut = f
	}
	if err := gunzipVerify(tr, bootOut, m.BootSize, m.BootSHA256); err != nil {
		return fmt.Errorf("BOOT image: %w", err)
	}
	if f, ok := bootOut.(*os.File); ok {
		if err := f.Close(); err != nil {
			return err
		}
	}
	j.logf("BOOT image: sha256 OK")

	if _, err := nextMember(tr, "root.img.gz"); err != nil {
		return err
	}
	if !write {
		j.phase("Checking the root image (not writing)")
		if err := gunzipVerify(tr, nil, m.RootSize, m.RootSHA256); err != nil {
			return fmt.Errorf("root image: %w", err)
		}
		j.logf("root image: sha256 OK")
		if _, err := tr.Next(); err != io.EOF {
			return fmt.Errorf("extra data after the root image")
		}
		j.finish(true, "The update file is OK (nothing was written)")
		return nil
	}

	// rootfs: 受け取りながら ab に流し込む。ab が展開して面へ書き、読み戻して照合する
	j.phase(fmt.Sprintf("Writing root to slot %s", strings.ToUpper(target)))
	cmd := exec.Command(*flagAB, "linux", "try", "root", strconv.FormatInt(m.RootSize, 10), m.RootSHA256)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	var outBuf strings.Builder
	cmd.Stdout, cmd.Stderr = &outBuf, &outBuf
	if err := cmd.Start(); err != nil {
		return err
	}
	_, copyErr := io.Copy(stdin, tr)
	stdin.Close()
	if copyErr == nil {
		j.phase("Reading root back and verifying")
	}
	waitErr := cmd.Wait()
	if copyErr != nil {
		return fmt.Errorf("the upload of the root image was cut off: %v", copyErr)
	}
	if waitErr != nil {
		return fmt.Errorf("writing root failed: %s", strings.TrimSpace(outBuf.String()))
	}
	j.logf("%s", strings.TrimSpace(outBuf.String()))

	if out, err := runAB(nil, "linux", "try", "relabel"); err != nil {
		return fmt.Errorf("cannot relabel root: %s", out)
	} else {
		j.logf("%s", out)
	}

	j.phase(fmt.Sprintf("Writing BOOT to slot %s", strings.ToUpper(target)))
	if out, err := runAB(nil, "linux", "try", "boot", bootPath); err != nil {
		return fmt.Errorf("writing BOOT failed: %s", out)
	} else {
		j.logf("%s", out)
	}

	if err := os.MkdirAll(dirOf(*flagReady), 0o755); err == nil {
		os.WriteFile(*flagReady, []byte(fmt.Sprintf("TARGET=%s\nVERSION=%s\n", target, m.Version)), 0o644)
	}
	j.finish(true, fmt.Sprintf("Slot %s is written. Reboot and try it to boot the new version", strings.ToUpper(target)))
	return nil
}

func dirOf(p string) string {
	if i := strings.LastIndex(p, "/"); i > 0 {
		return p[:i]
	}
	return "."
}

// ---------------------------------------------------------------- M コアと SPL

// SPL の imx-boot の確かめ。ab spl update が見るのは IVT だけなので、画面からは次も確かめる:
//   - この機体の device tree の compatible の並び (/proc/device-tree/compatible、例
//     "fsl,imx8mp-evk\0fsl,imx8mp\0") がファイルの中にある (U-Boot の DTB。8MP と 8MM を取り違えない)
//   - A/B 対応の SPL の印 (env の変数名 mcore_try) がある (A/B を知らない SPL に戻さない)
func checkSPL(b []byte) error {
	compat, err := os.ReadFile("/proc/device-tree/compatible")
	if err != nil || len(compat) == 0 {
		return fmt.Errorf("cannot read this device's compatible: %v", err)
	}
	if !bytes.Contains(b, compat) {
		return fmt.Errorf("this imx-boot is not for this device (its device tree does not have %q)",
			strings.ReplaceAll(strings.TrimRight(string(compat), "\x00"), "\x00", ", "))
	}
	if !bytes.Contains(b, []byte("mcore_try")) {
		return fmt.Errorf("this SPL is not A/B-aware (no mcore_try in it)")
	}
	return nil
}

// 本文 (ファイルそのもの) を /tmp に置き、確かめて ab に渡す。mark があれば、うまくいったら印を置く
func (s *server) fileOp(kind string, limit int64, check func([]byte) error, args func(path string) []string, mark string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.lockOp(w) {
			return
		}
		defer s.unlockOp()
		j := &job{Kind: kind, Total: r.ContentLength, Started: time.Now()}
		s.cur.Store(j)
		fail := func(msg string) {
			j.finish(false, "Failed: "+msg)
			io.Copy(io.Discard, io.LimitReader(r.Body, limit))
			writeJSON(w, http.StatusOK, j.snapshot())
		}
		b, err := io.ReadAll(io.LimitReader(countingReader{r: r.Body, n: &j.Received}, limit+1))
		if err != nil {
			fail("the upload was cut off: " + err.Error())
			return
		}
		if int64(len(b)) > limit {
			fail(fmt.Sprintf("the file is too large (limit %d bytes)", limit))
			return
		}
		j.logf("received %d bytes", len(b))
		if check != nil {
			if err := check(b); err != nil {
				fail(err.Error())
				return
			}
		}
		f, err := os.CreateTemp(*flagTmp, "ab-web-"+kind+"-*.bin")
		if err != nil {
			fail(err.Error())
			return
		}
		defer os.Remove(f.Name())
		if _, err := f.Write(b); err != nil {
			f.Close()
			fail(err.Error())
			return
		}
		f.Close()
		out, err := runAB(nil, args(f.Name())...)
		j.logf("%s", out)
		if err != nil {
			j.finish(false, "Failed")
			writeJSON(w, http.StatusOK, j.snapshot())
			return
		}
		if mark != "" {
			setMark(mark, kind)
		}
		j.finish(true, "Done")
		writeJSON(w, http.StatusOK, j.snapshot())
	}
}

// ab を呼ぶだけの操作 (再起動しない)。mark があれば、うまくいったら印を置く
func (s *server) plainOp(kind, mark string, args ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.lockOp(w) {
			return
		}
		defer s.unlockOp()
		j := &job{Kind: kind, Started: time.Now()}
		s.cur.Store(j)
		out, err := runAB(nil, args...)
		j.logf("%s", out)
		if err != nil {
			j.finish(false, "Failed")
		} else {
			if mark != "" {
				setMark(mark, kind)
			}
			j.finish(true, "Done")
		}
		writeJSON(w, http.StatusOK, j.snapshot())
	}
}

func setMark(path, kind string) {
	if err := os.MkdirAll(dirOf(path), 0o755); err == nil {
		os.WriteFile(path, []byte(fmt.Sprintf("LAST=%s\nDATE=%s\n", kind, time.Now().UTC().Format(time.RFC3339))), 0o644)
	}
}

func (s *server) reboot(w http.ResponseWriter, r *http.Request) {
	if !s.lockOp(w) {
		return
	}
	defer s.unlockOp()
	j := &job{Kind: "reboot", Started: time.Now()}
	s.cur.Store(j)
	j.finish(true, "Rebooting")
	resp := j.snapshot()
	resp["rebooting"] = true
	writeJSON(w, http.StatusOK, resp)
	go func() {
		time.Sleep(1500 * time.Millisecond)
		log.Print("rebooting")
		exec.Command("systemctl", "reboot").Run()
	}()
}

// ---------------------------------------------------------------- 試す・確定・戻す

// 再起動を伴う操作: ab には --no-reboot で頼み、返事を返してから再起動する
func (s *server) rebootingOp(kind string, args ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.lockOp(w) {
			return
		}
		defer s.unlockOp()
		j := &job{Kind: kind, Started: time.Now()}
		s.cur.Store(j)
		out, err := runAB(nil, append(args, "--no-reboot")...)
		j.logf("%s", out)
		if err != nil {
			j.finish(false, "Failed")
			writeJSON(w, http.StatusOK, j.snapshot())
			return
		}
		os.Remove(*flagReady)
		j.finish(true, "Rebooting")
		resp := j.snapshot()
		resp["rebooting"] = true
		writeJSON(w, http.StatusOK, resp)
		go func() {
			time.Sleep(1500 * time.Millisecond)
			log.Print("rebooting")
			exec.Command("systemctl", "reboot").Run()
		}()
	}
}

func (s *server) commit(w http.ResponseWriter, r *http.Request) {
	if !s.lockOp(w) {
		return
	}
	defer s.unlockOp()
	j := &job{Kind: "commit", Started: time.Now()}
	s.cur.Store(j)
	j.phase("Checking, then committing (waits up to 3 minutes for the boot to finish)")
	out, err := runAB(nil, "linux", "commit")
	j.logf("%s", out)
	if err != nil {
		j.finish(false, "Not committed (some checks failed)")
	} else {
		j.finish(true, "Committed")
	}
	writeJSON(w, http.StatusOK, j.snapshot())
}

// ---------------------------------------------------------------- HTTP

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

// 操作 (POST) には独自の見出し X-AB-Web を求める。ほかのサイトのページからの送信は、
// ブラウザがこの見出しを付ける前に CORS の問い合わせをし、このサーバーは許さないので届かない
func (s *server) guard(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		if r.Header.Get("X-AB-Web") != "1" {
			http.Error(w, "missing X-AB-Web header", http.StatusForbidden)
			return
		}
		next(w, r)
	}
}

func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	sub, _ := fs.Sub(webFS, "web")
	static := http.FileServer(http.FS(sub))
	mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		static.ServeHTTP(w, r)
	}))
	mux.HandleFunc("/api/status", s.status)
	mux.HandleFunc("/api/job", s.jobState)
	mux.HandleFunc("/api/linux/update", s.guard(s.update))
	mux.HandleFunc("/api/linux/arm", s.guard(s.rebootingOp("arm", "linux", "try", "arm")))
	mux.HandleFunc("/api/linux/commit", s.guard(s.commit))
	mux.HandleFunc("/api/linux/rollback", s.guard(s.rebootingOp("rollback", "linux", "rollback")))
	mux.HandleFunc("/api/mcore/update", s.guard(s.fileOp("mcore-update", 256<<10, nil,
		func(p string) []string { return []string{"mcore", "update", p, "--no-reboot"} }, "")))
	mux.HandleFunc("/api/mcore/rollback", s.guard(s.rebootingOp("mcore-rollback", "mcore", "rollback")))
	mux.HandleFunc("/api/spl/update", s.guard(s.fileOp("spl-update", 8<<20, checkSPL,
		func(p string) []string { return []string{"spl", "update", p, "--no-reboot"} }, *flagSPL)))
	mux.HandleFunc("/api/spl/rollback", s.guard(s.plainOp("spl-rollback", *flagSPL, "spl", "rollback", "--no-reboot")))
	mux.HandleFunc("/api/reboot", s.guard(s.reboot))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.touch()
		s.busy.Add(1)
		defer func() { s.busy.Add(-1); s.touch() }() // 長い書き込みの直後に終わらないよう、終わりでも触る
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
	log.Printf("ab-web %s: listening on %s", version, ln.Addr())
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}
