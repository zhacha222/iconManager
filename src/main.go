// iconManager —— 飞牛拓展图标管理（CGI 模式）
//
// 运行方式：单文件可执行，飞牛 trim_http_cgi 每次请求时启动一次，处理完退出。
// 不监听端口、无常驻进程，空闲零占用。
//
// 路由：/cgi/ThirdParty/iconManager/index.cgi/<path>
//   /                      → HTML 页面
//   /api/icons             → 列表
//   /api/icon?f=...        → 图标文件
//   /api/service?name=...  → 单条
//   /api/{create,update,delete,disable,enable,upload,reload}
package main

import (
	"bytes"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"html"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	_ "image/jpeg"
	"image/png"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "github.com/fyne-io/image/ico"
	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"

	_ "github.com/lib/pq"
)

const (
	dsn           = "host=/var/run/postgresql user=postgres dbname=appcenter sslmode=disable"
	selfAppName   = "iconManager"
	serviceUnit   = "trim_app_center.service"

	defaultControl = `{"show":0,"showRoute":0,"auth":0,"port":1,"path":1,"fullUrl":1,` +
		`"accessPerm":"editable","portPerm":"readonly","pathPerm":"readonly","fullUrlPerm":"editable"}`

)

var (
	db        *sql.DB
	selfAppID int64
	logf      *log.Logger
	reloadMu  sync.Mutex
)

type Icon struct {
	ID          int64  `json:"id"`
	ServiceName string `json:"service_name"`
	Title       string `json:"title"`
	Icon        string `json:"icon"`
	Type        string `json:"type"`
	URL         string `json:"url"`
	IsAdmin     bool   `json:"is_admin"`
	NoDisplay   bool   `json:"no_display"`
	Disabled    bool   `json:"disabled"`
	IconURL     string `json:"icon_url"`
	FullURL     string `json:"full_url"`
}

type BackupRecord struct {
	ServiceName string          `json:"service_name"`
	DisabledAt  string          `json:"disabled_at"`
	Row         json.RawMessage `json:"row"`
}

func main() {
	// 日志：CGI 下每次请求都会追加一行
	pkgVar := dataDir()
	os.MkdirAll(pkgVar, 0o755)
	if lf, err := os.OpenFile(filepath.Join(pkgVar, "cgi.log"),
		os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); err == nil {
		logf = log.New(lf, "", log.LstdFlags)
	} else {
		logf = log.New(os.Stderr, "", log.LstdFlags)
	}

	// 若在终端里直接运行（非 CGI 环境），提示用法
	if os.Getenv("REQUEST_METHOD") == "" && os.Getenv("GATEWAY_INTERFACE") == "" {
		fmt.Fprintln(os.Stderr, "这是飞牛 CGI 程序，需由 trim_http_cgi 调用。")
		fmt.Fprintln(os.Stderr, "访问：https://<NAS域名>/cgi/ThirdParty/iconManager/index.cgi/")
		os.Exit(1)
	}

	var err error
	db, err = sql.Open("postgres", dsn)
	if err != nil {
		cgiFail("打开数据库失败: " + err.Error())
		return
	}
	defer db.Close()
	db.SetMaxOpenConns(2)
	if err := db.Ping(); err != nil {
		cgiFail("数据库连接失败: " + err.Error())
		return
	}

	// app_id 不能写死（卸载重装会变）
	if err := db.QueryRow(`SELECT id FROM app WHERE app_name=$1`, selfAppName).Scan(&selfAppID); err != nil {
		cgiFail("无法解析本应用 app_id: " + err.Error())
		return
	}

	serveCGI()
}

// cgiFail 在 CGI 环境下输出错误页并结束
func cgiFail(msg string) {
	logf.Printf("ERROR: %s", msg)
	fmt.Println("Status: 500 Internal Server Error")
	fmt.Println("Content-Type: text/html; charset=utf-8")
	fmt.Println()
	fmt.Printf("<h2>iconManager 出错</h2><pre>%s</pre>", msg)
}

// serveCGI 解析 CGI 环境变量并派发
func serveCGI() {
	// 从 REQUEST_URI 或 PATH_INFO 取出 index.cgi 之后的路径
	uri := os.Getenv("REQUEST_URI")
	if uri == "" {
		uri = os.Getenv("PATH_INFO")
	}
	if i := strings.Index(uri, "?"); i >= 0 {
		uri = uri[:i]
	}
	path := "/"
	if i := strings.Index(uri, "index.cgi"); i >= 0 {
		path = uri[i+len("index.cgi"):]
		if path == "" {
			path = "/"
		}
	} else if pi := os.Getenv("PATH_INFO"); pi != "" {
		path = pi
	}

	method := os.Getenv("REQUEST_METHOD")
	qs := os.Getenv("QUERY_STRING")

	body, _ := io.ReadAll(os.Stdin)

	req := struct {
		Method string
		Path   string
		Query  string
		Body   []byte
	}{method, path, qs, body}

	logf.Printf("%s %s", req.Method, req.Path)

	// 管理员判定：CGI 由飞牛在调用前校验 NAS 登录态
	// 通过环境变量或请求头拿不到用户信息时，视为已登录（内网 + NAS 鉴权已生效）
	isAdmin := true
	if v := os.Getenv("HTTP_X_TRIM_ISADMIN"); v != "" {
		isAdmin = v == "true"
	}

	switch {
	case req.Path == "/" || req.Path == "":
		writeHTML()
	case req.Path == "/jump":
		apiJump(req.Query)
	case req.Path == "/api/icons":
		apiList(isAdmin)
	case req.Path == "/api/icon":
		apiIconFile(req.Query)
	case req.Path == "/api/proxy-image":
		apiProxyImage(req.Query, isAdmin)
	case req.Path == "/api/service":
		apiService(req.Query)
	case req.Path == "/api/create":
		apiCreate(req.Body, isAdmin)
	case req.Path == "/api/update":
		apiUpdate(req.Body, isAdmin)
	case req.Path == "/api/delete":
		apiDelete(req.Body, isAdmin)
	case req.Path == "/api/disable":
		apiDisable(req.Body, isAdmin)
	case req.Path == "/api/enable":
		apiEnable(req.Body, isAdmin)
	case req.Path == "/api/upload":
		apiUpload(req.Body, isAdmin)
	case req.Path == "/api/reload":
		apiReload(isAdmin)
	case req.Path == "/api/healthz":
		outJSON(200, map[string]string{"status": "ok"})
	default:
		outJSON(404, map[string]string{"error": "not found: " + req.Path})
	}
}

func writeHTML() {
	fmt.Println("Content-Type: text/html; charset=utf-8")
	fmt.Println("Cache-Control: no-store")
	fmt.Println()
	fmt.Print(indexHTML)
}

func outJSON(code int, v any) {
	b, _ := json.Marshal(v)
	fmt.Printf("Status: %d\n", code)
	fmt.Println("Content-Type: application/json; charset=utf-8")
	fmt.Println("Cache-Control: no-store")
	fmt.Println()
	fmt.Print(string(b))
}

func outErr(code int, msg string) { outJSON(code, map[string]string{"error": msg}) }

// ---------- 工具 ----------

func esc(s string) string {
	r := strings.NewReplacer("/", "_", "\\", "_", " ", "_", "..", "_")
	return r.Replace(s)
}

// appDir 返回应用安装目录（如 /vol2/@appcenter/iconManager）。
//
// CGI 由 trim_http_cgi 拉起，实测**不注入** TRIM_APPDEST / TRIM_PKGVAR，
// 只提供标准 CGI 变量（SCRIPT_FILENAME / REQUEST_METHOD 等），因此路径只能
// 从自身可执行文件位置推导：<APPDIR>/ui/index.cgi -> <APPDIR>。
func appDir() string {
	if v := os.Getenv("ICONMGR_APPDIR"); v != "" {
		return v
	}
	if exe, err := os.Executable(); err == nil {
		if real, e := filepath.EvalSymlinks(exe); e == nil {
			exe = real
		}
		d := filepath.Dir(exe)
		if filepath.Base(d) == "ui" {
			return filepath.Dir(d)
		}
		return d
	}
	// 常驻服务模式下平台才会注入
	if v := os.Getenv("TRIM_APPDEST"); v != "" {
		return v
	}
	return ""
}

// dataDir 返回可持久化的数据目录（如 /vol2/@appdata/iconManager）。
func dataDir() string {
	if v := os.Getenv("ICONMGR_DATA_DIR"); v != "" {
		return v
	}
	if v := os.Getenv("TRIM_PKGVAR"); v != "" {
		return v
	}
	if d := appDir(); d != "" {
		// <vol>/@appcenter/<app> -> <vol>/@appdata/<app>
		parent := filepath.Dir(d)
		if filepath.Base(parent) == "@appcenter" {
			return filepath.Join(filepath.Dir(parent), "@appdata", filepath.Base(d))
		}
		return filepath.Join(d, "data")
	}
	return "/tmp/iconManager"
}

func backupRoot() string { return filepath.Join(dataDir(), "backups") }

func backupDir(name string) string { return filepath.Join(backupRoot(), esc(name)) }

// imagesDir 返回图标存放目录。优先级：环境变量 > 安装目录推导 > 兜底。
// 不要硬编码 /vol2：不同设备卷号可能是 vol1、vol3 等。
func imagesDir() string {
	if v := os.Getenv("ICONMGR_IMAGES_DIR"); v != "" {
		return v
	}
	if d := appDir(); d != "" {
		return filepath.Join(d, "ui", "images")
	}
	return "/var/apps/iconManager/target/ui/images"
}

func iconURL(icon string) string {
	return "/api/icon?f=" + strings.ReplaceAll(strings.TrimSpace(icon), "{0}", "256")
}

// ---------- 查询 ----------

func queryIcons() ([]Icon, error) {
	rows, err := db.Query(`
		SELECT id, service_name, coalesce(title,''), coalesce(icon,''),
		       coalesce("type",''), coalesce(url,''), is_admin, no_display, coalesce(full_url,'')
		FROM app_service WHERE app_id = $1 ORDER BY id`, selfAppID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Icon, 0, 32)
	for rows.Next() {
		var ic Icon
		if err := rows.Scan(&ic.ID, &ic.ServiceName, &ic.Title, &ic.Icon,
			&ic.Type, &ic.URL, &ic.IsAdmin, &ic.NoDisplay, &ic.FullURL); err != nil {
			return nil, err
		}
		ic.IconURL = iconURL(ic.Icon)
		out = append(out, ic)
	}
	return out, rows.Err()
}

func loadDisabled() []Icon {
	root := backupRoot()
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	out := []Icon{}
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), "_") {
			continue
		}
		blob, err := os.ReadFile(filepath.Join(root, e.Name(), "record.json"))
		if err != nil {
			continue
		}
		var rec BackupRecord
		if json.Unmarshal(blob, &rec) != nil || rec.ServiceName == "" {
			continue
		}
		var row struct {
			ID        int64  `json:"id"`
			Title     string `json:"title"`
			Icon      string `json:"icon"`
			Type      string `json:"type"`
			URL       string `json:"url"`
			IsAdmin   bool   `json:"is_admin"`
			NoDisplay bool   `json:"no_display"`
		}
		_ = json.Unmarshal(rec.Row, &row)
		out = append(out, Icon{
			ID: row.ID, ServiceName: rec.ServiceName, Title: row.Title,
			Icon: row.Icon, Type: row.Type, URL: row.URL,
			IsAdmin: row.IsAdmin, NoDisplay: row.NoDisplay,
			Disabled: true, IconURL: iconURL(row.Icon),
		})
	}
	return out
}

// ---------- 图片处理 ----------
// cropCenterSquare 居中裁剪正方形区域（裁掉多余的长边部分，不拉伸）。
func cropCenterSquare(src image.Image) image.Image {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	side := w
	if h < side {
		side = h
	}
	if side <= 0 {
		return src
	}
	x0 := b.Min.X + (w-side)/2
	y0 := b.Min.Y + (h-side)/2
	r := image.Rect(x0, y0, x0+side, y0+side)
	type subImager interface{ SubImage(image.Rectangle) image.Image }
	if s, ok := src.(subImager); ok {
		return s.SubImage(r)
	}
	dst := image.NewRGBA(r)
	draw.Draw(dst, r, src, image.Point{x0, y0}, draw.Src)
	return dst
}

// resizeTo 双线性插值缩放到指定宽高（比最近邻平滑，缩小不糊）。
func resizeTo(src image.Image, w, h int) *image.RGBA {
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	if sw == 0 || sh == 0 || w <= 0 || h <= 0 {
		return dst
	}
	at := func(x, y int) (float64, float64, float64, float64) {
		if x < 0 {
			x = 0
		} else if x >= sw {
			x = sw - 1
		}
		if y < 0 {
			y = 0
		} else if y >= sh {
			y = sh - 1
		}
		c := color.RGBAModel.Convert(src.At(sb.Min.X+x, sb.Min.Y+y)).(color.RGBA)
		return float64(c.R), float64(c.G), float64(c.B), float64(c.A)
	}
	clamp := func(v float64) uint8 {
		if v < 0 {
			return 0
		}
		if v > 255 {
			return 255
		}
		return uint8(v + 0.5)
	}
	for y := 0; y < h; y++ {
		fy := (float64(y)+0.5)*float64(sh)/float64(h) - 0.5
		y0 := int(math.Floor(fy))
		wy := fy - float64(y0)
		for x := 0; x < w; x++ {
			fx := (float64(x)+0.5)*float64(sw)/float64(w) - 0.5
			x0 := int(math.Floor(fx))
			wx := fx - float64(x0)
			r00, g00, b00, a00 := at(x0, y0)
			r10, g10, b10, a10 := at(x0+1, y0)
			r01, g01, b01, a01 := at(x0, y0+1)
			r11, g11, b11, a11 := at(x0+1, y0+1)
			mix := func(p00, p10, p01, p11 float64) uint8 {
				top := p00*(1-wx) + p10*wx
				bot := p01*(1-wx) + p11*wx
				return clamp(top*(1-wy) + bot*wy)
			}
			dst.SetRGBA(x, y, color.RGBA{
				mix(r00, r10, r01, r11),
				mix(g00, g10, g01, g11),
				mix(b00, b10, b01, b11),
				mix(a00, a10, a01, a11),
			})
		}
	}
	return dst
}

// maxIconBytes 限制原始图片大小（下载/上传统一）
const maxIconBytes = 8 << 20

// supportedFormats 供前端与错误提示使用
const supportedFormats = "PNG / JPEG / GIF / WebP / BMP / TIFF / ICO"

// decodeAny 解析任意已注册格式，返回图像与识别到的格式名。
// 若首帧解码失败且是 GIF，会尝试取第一帧（GIF 的 image.Decode 本就返回首帧）。
func decodeAny(data []byte) (image.Image, string, error) {
	img, format, err := image.Decode(bytes.NewReader(data))
	if err == nil {
		return img, format, nil
	}
	// image.Decode 失败时，再试一次 GIF（部分动图 image.Decode 不支持，需 gif.DecodeAll）
	if g, e2 := gif.DecodeAll(bytes.NewReader(data)); e2 == nil && len(g.Image) > 0 {
		return g.Image[0], "gif", nil
	}
	return nil, "", err
}

// fetchImageFromURL 从 http(s) URL 拉取图片，带超时与大小上限。
func fetchImageFromURL(raw string) ([]byte, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, fmt.Errorf("URL 为空")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("URL 格式错误: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("只支持 http/https，收到 %q", u.Scheme)
	}
	client := &http.Client{
		Timeout: 15 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("重定向次数过多")
			}
			return nil
		},
	}
	req, err := http.NewRequest("GET", u.String(), nil)
	if err != nil {
		return nil, err
	}
	// 部分站点会拒绝没有 UA/Referer 的请求
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; iconManager/1.0)")
	req.Header.Set("Accept", "image/avif,image/webp,image/png,image/*,*/*;q=0.8")
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("下载失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("下载失败: HTTP %d", resp.StatusCode)
	}
	// 只读上限 +1 字节，用于判断是否超限
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxIconBytes+1))
	if err != nil {
		return nil, fmt.Errorf("读取失败: %w", err)
	}
	if len(data) > maxIconBytes {
		return nil, fmt.Errorf("图片超过 %d MB 上限", maxIconBytes>>20)
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("下载内容为空")
	}
	return data, nil
}

// stripDataURI 剥掉 data:image/...;base64, 前缀（格式不限定，修复原先只认 png 的缺陷）
func stripDataURI(s string) string {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "data:") {
		return s
	}
	if i := strings.Index(s, ","); i >= 0 {
		return s[i+1:]
	}
	return s
}

// safeIconName 校验图标文件名，只允许「字母数字下划线横线点」，拒绝路径穿越。
func safeIconName(n string) bool {
	n = strings.TrimSpace(n)
	if n == "" || len(n) > 128 {
		return false
	}
	if n != filepath.Base(n) || strings.Contains(n, "..") {
		return false
	}
	for _, r := range n {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') || r == '_' || r == '-' || r == '.'
		if !ok {
			return false
		}
	}
	return true
}

// composeSquare 生成 sz×sz 图标画布。
//   mode == "contain"：不裁剪，等比缩放后居中放在画布上（留边）
//   其它（默认 "crop"）：先居中裁剪成正方形再缩放，不变形
func composeSquare(src image.Image, sz int, mode string) *image.RGBA {
	canvas := image.NewRGBA(image.Rect(0, 0, sz, sz))
	draw.Draw(canvas, canvas.Bounds(), &image.Uniform{color.White}, image.Point{}, draw.Src)

	b := src.Bounds()
	bw, bh := b.Dx(), b.Dy()
	if bw <= 0 || bh <= 0 {
		return canvas
	}

	if mode == "contain" {
		w, h := sz, sz
		if bw > bh {
			h = int(float64(sz)*float64(bh)/float64(bw) + 0.5)
		} else {
			w = int(float64(sz)*float64(bw)/float64(bh) + 0.5)
		}
		if w < 1 {
			w = 1
		}
		if h < 1 {
			h = 1
		}
		out := resizeTo(src, w, h)
		dr := image.Rect((sz-w)/2, (sz-h)/2, (sz-w)/2+w, (sz-h)/2+h)
		draw.Draw(canvas, dr, out, image.Point{}, draw.Over)
		return canvas
	}

	// 默认：居中裁剪正方形
	sq := cropCenterSquare(src)
	out := resizeTo(sq, sz, sz)
	draw.Draw(canvas, canvas.Bounds(), out, image.Point{}, draw.Over)
	return canvas
}

func saveIconSizes(baseName string, data []byte, mode string) (string, error) {
	src, format, err := decodeAny(data)
	if err != nil {
		return "", fmt.Errorf("无法解析图片（支持 %s）: %w", supportedFormats, err)
	}
	if logf != nil {
		logf.Printf("图标解码成功: format=%s size=%d mode=%s", format, len(data), mode)
	}
	os.MkdirAll(imagesDir(), 0o755)
	for _, sz := range []int{256, 64} {
		canvas := composeSquare(src, sz, mode)
		p := filepath.Join(imagesDir(), fmt.Sprintf("%s_%d.png", baseName, sz))
		f, err := os.Create(p)
		if err != nil {
			return "", err
		}
		err = png.Encode(f, canvas)
		f.Close()
		if err != nil {
			return "", err
		}
		os.Chmod(p, 0o644)
	}
	return fmt.Sprintf("%s_256.png", baseName), nil
}

// ---------- API ----------

func apiList(isAdmin bool) {
	icons, err := queryIcons()
	if err != nil {
		outErr(500, "查询失败: "+err.Error())
		return
	}
	live := map[string]bool{}
	for _, ic := range icons {
		live[ic.ServiceName] = true
	}
	off := []Icon{}
	for _, d := range loadDisabled() {
		if !live[d.ServiceName] {
			off = append(off, d)
		}
	}
	sort.Slice(icons, func(i, j int) bool { return icons[i].ServiceName < icons[j].ServiceName })
	sort.Slice(off, func(i, j int) bool { return off[i].ServiceName < off[j].ServiceName })
	outJSON(200, map[string]any{
		"data":     append(icons, off...),
		"total":    len(icons) + len(off),
		"enabled":  len(icons),
		"disabled": len(off),
		"is_admin": isAdmin,
	})
}

func apiIconFile(query string) {
	var f string
	for _, kv := range strings.Split(query, "&") {
		if strings.HasPrefix(kv, "f=") {
			f, _ = urlUnescape(kv[2:])
		}
	}
	if f == "" {
		fmt.Println("Status: 404 Not Found")
		fmt.Println()
		return
	}
	base := filepath.Base(f)
	if base == "" || base == "." || base == ".." || strings.ContainsAny(base, `/\`) {
		fmt.Println("Status: 400 Bad Request")
		fmt.Println()
		return
	}
	b, err := os.ReadFile(filepath.Join(imagesDir(), base))
	if err != nil {
		fmt.Println("Status: 404 Not Found")
		fmt.Println()
		return
	}
	ct := "application/octet-stream"
	switch strings.ToLower(filepath.Ext(base)) {
	case ".png":
		ct = "image/png"
	case ".jpg", ".jpeg":
		ct = "image/jpeg"
	case ".svg":
		ct = "image/svg+xml"
	}
	fmt.Println("Content-Type: " + ct)
	fmt.Println("Cache-Control: public, max-age=60")
	fmt.Println()
	os.Stdout.Write(b)
}

func urlUnescape(s string) (string, error) {
	// 简易百分号解码
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			var v int
			_, err := fmt.Sscanf(s[i+1:i+3], "%02x", &v)
			if err == nil {
				b.WriteByte(byte(v))
				i += 2
				continue
			}
		}
		if s[i] == '+' {
			b.WriteByte(' ')
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String(), nil
}

func apiService(query string) {
	var name string
	for _, kv := range strings.Split(query, "&") {
		if strings.HasPrefix(kv, "name=") {
			name, _ = urlUnescape(kv[5:])
		}
	}
	if name == "" {
		outErr(400, "缺少 name")
		return
	}
	var ic Icon
	err := db.QueryRow(`
		SELECT id, service_name, coalesce(title,''), coalesce(icon,''),
		       coalesce("type",''), coalesce(url,''), is_admin, no_display, coalesce(full_url,'')
		FROM app_service WHERE app_id=$1 AND service_name=$2`, selfAppID, name).
		Scan(&ic.ID, &ic.ServiceName, &ic.Title, &ic.Icon, &ic.Type, &ic.URL,
			&ic.IsAdmin, &ic.NoDisplay, &ic.FullURL)
	if err == sql.ErrNoRows {
		outErr(404, "不存在")
		return
	}
	if err != nil {
		outErr(500, err.Error())
		return
	}
	ic.IconURL = iconURL(ic.Icon)
	outJSON(200, ic)
}

type payload struct {
	ServiceName string `json:"service_name"`
	Title       string `json:"title"`
	Type        string `json:"type"`
	URL         string `json:"url"`
	IsAdmin     bool   `json:"is_admin"`
	IconBase64  string `json:"icon_base64"`
	IconName    string `json:"icon_name"` // 已由 /api/upload 落盘的图标文件名，直接复用
	FullUrl     string `json:"full_url"`  // 自定义 URL（反向代理/公网优先地址）
}

func (p *payload) normalize() error {
	p.ServiceName = strings.TrimSpace(p.ServiceName)
	p.Title = strings.TrimSpace(p.Title)
	p.Type = strings.TrimSpace(p.Type)
	p.URL = strings.TrimSpace(p.URL)
	if p.Title == "" {
		return fmt.Errorf("图标名称不能为空")
	}
	if p.Type != "url" && p.Type != "iframe" {
		return fmt.Errorf("打开方式必须是 url 或 iframe")
	}
	if p.URL == "" {
		return fmt.Errorf("访问地址不能为空")
	}
	return nil
}

func apiCreate(body []byte, isAdmin bool) {
	if !isAdmin {
		outErr(403, "仅管理员可操作")
		return
	}
	var p payload
	if err := json.Unmarshal(body, &p); err != nil {
		outErr(400, "请求格式错误")
		return
	}
	if err := p.normalize(); err != nil {
		outErr(400, err.Error())
		return
	}
	if p.ServiceName == "" {
		p.ServiceName = "customIcon." + strconv.FormatInt(time.Now().Unix(), 10)
	}
	if !strings.HasPrefix(p.ServiceName, "customIcon.") && !strings.HasPrefix(p.ServiceName, "iconManager.") {
		p.ServiceName = "customIcon." + p.ServiceName
	}

	var n int
	db.QueryRow(`SELECT count(*) FROM app_service WHERE service_name=$1`, p.ServiceName).Scan(&n)
	if n > 0 {
		outErr(409, "服务名称已存在")
		return
	}

	iconPath := "ui/images/icon_{0}.png"
	if strings.TrimSpace(p.IconBase64) != "" {
		raw, err := base64.StdEncoding.DecodeString(stripDataURI(p.IconBase64))
		if err != nil {
			outErr(400, "图标 base64 解析失败")
			return
		}
		name, e := saveIconSizes(esc(p.ServiceName), raw, "crop")
		if e != nil {
			outErr(400, "图标保存失败: "+e.Error())
			return
		}
		iconPath = "ui/images/" + name
	} else if n := strings.TrimSpace(p.IconName); n != "" {
		// 已由 /api/upload 落盘（含从 URL 获取的），校验存在后直接引用
		if !safeIconName(n) {
			outErr(400, "图标文件名不合法")
			return
		}
		if _, e := os.Stat(filepath.Join(imagesDir(), filepath.Base(n))); e != nil {
			outErr(400, "图标文件不存在，请重新上传")
			return
		}
		iconPath = "ui/images/" + filepath.Base(n)
	}

	var newID int64
	err := db.QueryRow(`
		INSERT INTO app_service (app_id, service_name, title, icon, "type", url,
		                         default_url, is_admin, control, full_url, no_display)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,false) RETURNING id`,
		selfAppID, p.ServiceName, p.Title, iconPath, p.Type, p.URL, p.URL,
		p.IsAdmin, defaultControl, strings.TrimSpace(p.FullUrl)).Scan(&newID)
	if err != nil {
		outErr(500, "新增失败: "+err.Error())
		return
	}
	logf.Printf("新增 %s id=%d", p.ServiceName, newID)
	outJSON(200, map[string]any{"ok": true, "id": newID, "message": "新增成功"})
}

// lookupServiceName 按容错规则找回真实的 service_name 与图标字段：
//  1. 精确匹配
//  2. 「customIcon. + 原名」补前缀匹配（与 apiCreate 规则一致）
//  3. 按「剥掉 customIcon. 前缀并 TrimSpace 后相等」匹配，兼容点后带空格的名字
//
// 返回真实 service_name（供 UPDATE 使用），找不到返回 sql.ErrNoRows。
func lookupServiceName(input string) (string, string, error) {
	want := strings.TrimSpace(input)

	var ic string
	err := db.QueryRow(`SELECT coalesce(icon,'') FROM app_service WHERE app_id=$1 AND service_name=$2`,
		selfAppID, input).Scan(&ic)
	if err == nil {
		return input, ic, nil
	}
	if err != sql.ErrNoRows {
		return "", "", err
	}

	if !strings.HasPrefix(input, "customIcon.") && !strings.HasPrefix(input, "iconManager.") {
		alt := "customIcon." + input
		err = db.QueryRow(`SELECT coalesce(icon,'') FROM app_service WHERE app_id=$1 AND service_name=$2`,
			selfAppID, alt).Scan(&ic)
		if err == nil {
			return alt, ic, nil
		}
		if err != sql.ErrNoRows {
			return "", "", err
		}
	}

	rows, qerr := db.Query(`SELECT service_name, coalesce(icon,'') FROM app_service WHERE app_id=$1`, selfAppID)
	if qerr != nil {
		return "", "", qerr
	}
	defer rows.Close()
	for rows.Next() {
		var sn, ic2 string
		if rows.Scan(&sn, &ic2) != nil {
			continue
		}
		if serviceNameEquals(sn, input, want) {
			return sn, ic2, nil
		}
	}
	return "", "", sql.ErrNoRows
}

// serviceNameEquals 判断输入是否指向该条 service_name（纯函数，便于单测）。
func serviceNameEquals(stored, input, wantTrim string) bool {
	stripped := strings.TrimSpace(strings.TrimPrefix(stored, "customIcon."))
	if strings.TrimSpace(stored) == wantTrim || stripped == wantTrim {
		return true
	}
	return strings.TrimSpace(strings.TrimPrefix(input, "customIcon.")) == stripped
}

func apiUpdate(body []byte, isAdmin bool) {
	if !isAdmin {
		outErr(403, "仅管理员可操作")
		return
	}
	var p payload
	if err := json.Unmarshal(body, &p); err != nil {
		outErr(400, "请求格式错误")
		return
	}
	if p.ServiceName == "" {
		outErr(400, "缺少 service_name")
		return
	}
	if err := p.normalize(); err != nil {
		outErr(400, err.Error())
		return
	}

	sn, cur, err := lookupServiceName(p.ServiceName)
	if err == sql.ErrNoRows {
		outErr(404, "不存在（service_name="+p.ServiceName+"）")
		return
	}
	if err != nil {
		outErr(500, err.Error())
		return
	}
	p.ServiceName = sn

	iconPath := cur
	if strings.TrimSpace(p.IconBase64) != "" {
		raw, err := base64.StdEncoding.DecodeString(stripDataURI(p.IconBase64))
		if err != nil {
			outErr(400, "图标 base64 解析失败")
			return
		}
		name, e := saveIconSizes(esc(p.ServiceName), raw, "crop")
		if e != nil {
			outErr(400, "图标保存失败: "+e.Error())
			return
		}
		iconPath = "ui/images/" + name
	} else if n := strings.TrimSpace(p.IconName); n != "" {
		if !safeIconName(n) {
			outErr(400, "图标文件名不合法")
			return
		}
		if _, e := os.Stat(filepath.Join(imagesDir(), filepath.Base(n))); e != nil {
			outErr(400, "图标文件不存在，请重新上传")
			return
		}
		iconPath = "ui/images/" + filepath.Base(n)
	}

	_, err = db.Exec(`UPDATE app_service SET title=$1, icon=$2, "type"=$3, url=$4,
		default_url=$5, is_admin=$6, full_url=$9 WHERE app_id=$7 AND service_name=$8`,
		p.Title, iconPath, p.Type, p.URL, p.URL, p.IsAdmin, selfAppID, p.ServiceName, strings.TrimSpace(p.FullUrl))
	if err != nil {
		outErr(500, "更新失败: "+err.Error())
		return
	}
	outJSON(200, map[string]any{"ok": true, "message": "更新成功"})
}

func apiDelete(body []byte, isAdmin bool) {
	if !isAdmin {
		outErr(403, "仅管理员可操作")
		return
	}
	var req struct {
		ServiceName string `json:"service_name"`
	}
	if err := json.Unmarshal(body, &req); err != nil || req.ServiceName == "" {
		outErr(400, "缺少 service_name")
		return
	}
	res, err := db.Exec(`DELETE FROM app_service WHERE app_id=$1 AND service_name=$2`,
		selfAppID, req.ServiceName)
	if err != nil {
		outErr(500, err.Error())
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		outErr(404, "不存在")
		return
	}
	os.RemoveAll(backupDir(req.ServiceName))
	logf.Printf("永久删除 %s", req.ServiceName)
	outJSON(200, map[string]any{"ok": true, "message": "已删除"})
}

func apiDisable(body []byte, isAdmin bool) {
	if !isAdmin {
		outErr(403, "仅管理员可操作")
		return
	}
	var req struct {
		ServiceName string `json:"service_name"`
	}
	if err := json.Unmarshal(body, &req); err != nil || req.ServiceName == "" {
		outErr(400, "缺少 service_name")
		return
	}

	var rowJSON []byte
	err := db.QueryRow(`SELECT row_to_json(t) FROM (
		SELECT * FROM app_service WHERE app_id=$1 AND service_name=$2) t`,
		selfAppID, req.ServiceName).Scan(&rowJSON)
	if err == sql.ErrNoRows {
		outErr(404, "不存在")
		return
	}
	if err != nil {
		outErr(500, "读取失败: "+err.Error())
		return
	}

	dir := backupDir(req.ServiceName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		outErr(500, "创建备份目录失败")
		return
	}
	rec := BackupRecord{ServiceName: req.ServiceName,
		DisabledAt: time.Now().Format(time.RFC3339), Row: rowJSON}
	blob, _ := json.MarshalIndent(rec, "", "  ")
	recPath := filepath.Join(dir, "record.json")
	if err := os.WriteFile(recPath, blob, 0o644); err != nil {
		outErr(500, "写备份失败")
		return
	}
	check, err := os.ReadFile(recPath)
	if err != nil || len(check) == 0 || !strings.Contains(string(check), `"service_name"`) {
		outErr(500, "备份校验失败，已中止")
		return
	}

	var tmp map[string]any
	if json.Unmarshal(rowJSON, &tmp) == nil {
		if v, ok := tmp["icon"].(string); ok && v != "" {
			if b, e := os.ReadFile(filepath.Join(imagesDir(), filepath.Base(v))); e == nil {
				os.WriteFile(filepath.Join(dir, filepath.Base(v)), b, 0o644)
			}
		}
	}

	res, err := db.Exec(`DELETE FROM app_service WHERE app_id=$1 AND service_name=$2`,
		selfAppID, req.ServiceName)
	if err != nil {
		outErr(500, "删除失败（备份保留）: "+err.Error())
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		outErr(404, "未删除")
		return
	}
	logf.Printf("关闭 %s", req.ServiceName)
	outJSON(200, map[string]any{"ok": true, "message": "已关闭"})
}

func apiEnable(body []byte, isAdmin bool) {
	if !isAdmin {
		outErr(403, "仅管理员可操作")
		return
	}
	var req struct {
		ServiceName string `json:"service_name"`
	}
	if err := json.Unmarshal(body, &req); err != nil || req.ServiceName == "" {
		outErr(400, "缺少 service_name")
		return
	}

	dir := backupDir(req.ServiceName)
	blob, err := os.ReadFile(filepath.Join(dir, "record.json"))
	if err != nil {
		outErr(404, "找不到备份")
		return
	}
	var rec BackupRecord
	if err := json.Unmarshal(blob, &rec); err != nil || len(rec.Row) == 0 {
		outErr(500, "备份损坏")
		return
	}

	var exist int
	db.QueryRow(`SELECT count(*) FROM app_service WHERE app_id=$1 AND service_name=$2`,
		selfAppID, req.ServiceName).Scan(&exist)
	if exist > 0 {
		outErr(409, "已存在")
		return
	}

	var tmp map[string]any
	if json.Unmarshal(rec.Row, &tmp) == nil {
		if v, ok := tmp["icon"].(string); ok && v != "" {
			base := filepath.Base(v)
			dst := filepath.Join(imagesDir(), base)
			if _, e := os.Stat(dst); os.IsNotExist(e) {
				if b, e2 := os.ReadFile(filepath.Join(dir, base)); e2 == nil {
					os.WriteFile(dst, b, 0o644)
				}
			}
		}
	}

	var newID int64
	err = db.QueryRow(`INSERT INTO app_service
		SELECT * FROM json_populate_record(NULL::app_service, $1::json) RETURNING id`,
		string(rec.Row)).Scan(&newID)
	if err != nil {
		outErr(500, "恢复失败: "+err.Error())
		return
	}
	arch := filepath.Join(backupRoot(), "_restored")
	os.MkdirAll(arch, 0o755)
	os.Rename(dir, filepath.Join(arch, esc(req.ServiceName)+"-"+time.Now().Format("20060102-150405")))
	logf.Printf("开启 %s id=%d", req.ServiceName, newID)
	outJSON(200, map[string]any{"ok": true, "id": newID, "message": "已开启"})
}

func apiUpload(body []byte, isAdmin bool) {
	if !isAdmin {
		outErr(403, "仅管理员可操作")
		return
	}
	var req struct {
		FileName string `json:"file_name"`
		Base64   string `json:"base64"`
		ImageURL string `json:"image_url"` // 从 URL 获取图标
		CropMode string `json:"crop_mode"` // crop(默认居中裁剪) / contain
	}
	if err := json.Unmarshal(body, &req); err != nil {
		outErr(400, "参数解析失败")
		return
	}

	var raw []byte
	var name string

	switch {
	case strings.TrimSpace(req.ImageURL) != "":
		// 从 URL 拉取
		data, err := fetchImageFromURL(req.ImageURL)
		if err != nil {
			outErr(400, err.Error())
			return
		}
		raw = data
		// 文件名优先取 URL 最后一段
		if u, e := url.Parse(strings.TrimSpace(req.ImageURL)); e == nil {
			base := filepath.Base(u.Path)
			name = esc(strings.TrimSuffix(base, filepath.Ext(base)))
		}
	case strings.TrimSpace(req.Base64) != "":
		data, err := base64.StdEncoding.DecodeString(stripDataURI(req.Base64))
		if err != nil {
			outErr(400, "base64 解析失败")
			return
		}
		raw = data
		name = esc(strings.TrimSuffix(req.FileName, filepath.Ext(req.FileName)))
	default:
		outErr(400, "缺少图片数据")
		return
	}

	if len(raw) > maxIconBytes {
		outErr(400, fmt.Sprintf("图片不能超过 %d MB", maxIconBytes>>20))
		return
	}
	if name == "" || name == "." {
		name = fmt.Sprintf("upload_%d", time.Now().Unix())
	}
	if len(name) > 40 {
		name = name[:40]
	}
	fn, err := saveIconSizes(name, raw, req.CropMode)
	if err != nil {
		outErr(400, err.Error())
		return
	}
	outJSON(200, map[string]any{"ok": true, "icon_name": fn})
}

// apiProxyImage 代理拉取图片并直接返回二进制（同源）。
// 作用：「从 URL 获取图标」时，前端要把图片画进 canvas 做自定义裁剪，
// 跨域图片会污染 canvas（toDataURL 抛错），经本接口同源返回即可正常裁剪。
// apiJump 外部链接跳转页。
// 背景：飞牛桌面（app_service.url → trim_sac.entry）只解析含 ${host} 的地址，
// 直接存 https://外部域名 会把 host/protocol 丢掉只剩 path。官方 customIcon 的做法是
// 存 http://${host}/cgi/ThirdParty/<app>/index.cgi/?toURL=<外部URL>，打开后由跳转页跳到目标。
// 本应用用独立的 /jump?to= 跳转页实现同样效果，不依赖官方 customIcon 扩展。
func apiJump(query string) {
	vals, err := url.ParseQuery(query)
	if err != nil {
		outErr(400, "参数错误")
		return
	}
	to := strings.TrimSpace(vals.Get("to"))
	if !strings.HasPrefix(to, "http://") && !strings.HasPrefix(to, "https://") {
		outErr(400, "非法的跳转目标（仅允许 http/https 外部链接）")
		return
	}
	// JSON 编码作为 JS 字符串字面量（防 </script> 注入），HTML 转义用于 href
	blob, _ := json.Marshal(to)
	jsLit := strings.ReplaceAll(string(blob), "</", "<\\/")
	href := html.EscapeString(to)
	page := `<!DOCTYPE html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>正在跳转…</title></head>` +
		`<body style="font-family:system-ui,sans-serif;background:#f5f7fa;color:#303133;text-align:center;padding-top:80px">` +
		`<p style="font-size:16px">正在打开外部链接…</p>` +
		`<p><a id="go" href="` + href + `" style="color:#409eff;font-size:14px;word-break:break-all">` + href + `</a></p>` +
		`<script>location.replace(` + jsLit + `);</script></body></html>`
	writeRawHTML(page)
}

func writeRawHTML(s string) {
	fmt.Println("Content-Type: text/html; charset=utf-8")
	fmt.Println("Cache-Control: no-store")
	fmt.Println()
	fmt.Print(s)
}
func apiProxyImage(rawQuery string, isAdmin bool) {
	if !isAdmin {
		outErr(403, "仅管理员可操作")
		return
	}
	vals, err := url.ParseQuery(rawQuery)
	if err != nil {
		outErr(400, "参数错误")
		return
	}
	imgURL := strings.TrimSpace(vals.Get("url"))
	if imgURL == "" {
		outErr(400, "缺少 url")
		return
	}
	data, err := fetchImageFromURL(imgURL)
	if err != nil {
		outErr(400, err.Error())
		return
	}
	ct := http.DetectContentType(data)
	if strings.HasPrefix(ct, "text/html") {
		ct = "application/octet-stream"
	}
	fmt.Println("Content-Type: " + ct)
	fmt.Println("Cache-Control: no-store")
	fmt.Println()
	os.Stdout.Write(data)
}
func apiReload(isAdmin bool) {
	if !isAdmin {
		outErr(403, "仅管理员可操作")
		return
	}
	reloadMu.Lock()
	defer reloadMu.Unlock()
	logf.Println("重载 trim_app_center ...")
	// CGI 是短命进程，不能同步等 systemd 重启（会被 SIGKILL 打断）
	// 用 systemd-run 脱离当前会话，异步执行
	cmd := exec.Command("systemd-run", "--no-block", "--collect",
		"--unit=iconmgr-reload-"+strconv.FormatInt(time.Now().UnixNano(), 10),
		"systemctl", "restart", serviceUnit)
	out, err := cmd.CombinedOutput()
	if err != nil {
		// 退路：直接 nohup 后台跑
		sh := exec.Command("sh", "-c",
			"nohup systemctl restart "+serviceUnit+" >/dev/null 2>&1 &")
		if e2 := sh.Start(); e2 != nil {
			outErr(500, "重载失败: "+err.Error()+" / "+string(out)+" / "+e2.Error())
			return
		}
		sh.Process.Release()
	}
	logf.Println("已提交重载任务")
	outJSON(200, map[string]any{"ok": true, "message": "已提交重载，约 5 秒后生效"})
}
