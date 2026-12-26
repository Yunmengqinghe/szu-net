// Package update downloads release assets from the project's GitHub repository.
package update

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const releases = "https://github.com/Yunmengqinghe/szu-net/releases/"
const maxArchive = 32 << 20

func Client() *http.Client {
	return &http.Client{Timeout: 2 * time.Minute, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		host := req.URL.Hostname()
		if len(via) > 5 || req.URL.Scheme != "https" || req.URL.User != nil || host != "github.com" && !strings.HasSuffix(host, ".githubusercontent.com") {
			return errors.New("拒绝发行包重定向")
		}
		return nil
	}}
}

type Release struct {
	Version, Asset string
	Newer          bool
	digest         []byte
}

var stableVersion = regexp.MustCompile(`^v(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})$`)

func newer(version, current string) bool {
	a, b := stableVersion.FindStringSubmatch(version), stableVersion.FindStringSubmatch(current)
	if a == nil || b == nil {
		return false
	}
	for i := 1; i <= 3; i++ {
		x, _ := strconv.Atoi(a[i])
		y, _ := strconv.Atoi(b[i])
		if x != y {
			return x > y
		}
	}
	return false
}

func fetch(ctx context.Context, client *http.Client, path string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, releases+path, nil)
	if err != nil {
		return nil, err
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("下载失败: %w", err)
	}
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		return nil, fmt.Errorf("%s 下载失败，HTTP %d", path, res.StatusCode)
	}
	return res.Body, nil
}

func Check(ctx context.Context, client *http.Client, target, current string) (Release, error) {
	body, err := fetch(ctx, client, "latest/download/szu-net-checksums.txt")
	if err != nil {
		return Release{}, err
	}
	defer body.Close()
	const maxManifest = 64 << 10
	data, err := io.ReadAll(io.LimitReader(body, maxManifest+1))
	if err != nil {
		return Release{}, err
	}
	header, rows, _ := strings.Cut(string(data), "\n")
	version, ok := strings.CutPrefix(header, "version ")
	if len(data) > maxManifest || !ok || !stableVersion.MatchString(version) {
		return Release{}, errors.New("发行清单版本无效")
	}
	r := Release{Version: version, Asset: "szu-net-" + target + ".zip", Newer: newer(version, current)}
	for _, row := range strings.Split(rows, "\n") {
		fields := strings.Fields(row)
		if len(fields) != 2 || fields[1] != r.Asset {
			continue
		}
		hash, err := hex.DecodeString(fields[0])
		if err != nil || len(hash) != sha256.Size || r.digest != nil {
			return Release{}, errors.New("发行清单中的校验值无效或重复")
		}
		r.digest = hash
	}
	if r.digest == nil {
		return Release{}, fmt.Errorf("发行清单缺少 %s", r.Asset)
	}
	return r, nil
}

// Download 落盘后校验，限制压缩和解压大小，避免占用路由器的大块内存。
func (r Release) Download(ctx context.Context, client *http.Client, dest string) error {
	if !r.Newer {
		return errors.New("未确认有新版")
	}
	body, err := fetch(ctx, client, "download/szu-net-"+r.Version+"/"+r.Asset)
	if err != nil {
		return err
	}
	defer body.Close()
	zipPath := dest + ".zip"
	f, err := os.OpenFile(zipPath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer os.Remove(zipPath)
	defer f.Close()
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, hash), io.LimitReader(body, maxArchive+1))
	if err != nil {
		return err
	}
	if n > maxArchive || !bytes.Equal(hash.Sum(nil), r.digest) {
		return errors.New("发行包过大或 SHA-256 校验失败")
	}
	z, err := zip.NewReader(f, n)
	if err != nil {
		return err
	}
	name := "szu-net"
	if strings.HasPrefix(r.Asset, "szu-net-windows-") {
		name += ".exe"
	}
	if len(z.File) != 1 || z.File[0].Name != name || !z.File[0].Mode().IsRegular() || z.File[0].UncompressedSize64 > maxArchive || z.File[0].UncompressedSize64 == 0 {
		return errors.New("发行包内容无效")
	}
	src, err := z.File[0].Open()
	if err != nil {
		return err
	}
	defer src.Close()
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, src)
	if err = errors.Join(err, out.Sync(), out.Close()); err != nil {
		os.Remove(dest)
	}
	return err
}

var ErrRestore = errors.New("恢复旧程序失败")

// Replace 保留可恢复的旧文件，直到新版通过启动检查。调用方独占暂存目录。
func Replace(exe, stage string, verify func() error) error {
	backup := stage + ".old"
	// Windows 不能直接覆盖正在执行的文件，先移走旧映像。
	if runtime.GOOS == "windows" {
		if err := os.Rename(exe, backup); err != nil {
			return err
		}
	} else if err := os.Link(exe, backup); err != nil {
		return err
	}
	err := os.Rename(stage, exe)
	if err == nil {
		err = verify()
		if err == nil {
			return nil
		}
	} else if runtime.GOOS != "windows" {
		os.Remove(backup)
		return err
	}
	if restore := os.Rename(backup, exe); restore != nil {
		return fmt.Errorf("%w，%w，备份位于 %s: %v", err, ErrRestore, backup, restore)
	}
	return err
}
