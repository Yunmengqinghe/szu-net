package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"szu-net/internal/platform"
)

var ErrMissingCredentials = errors.New("username 和 password 均不能为空")

const DefaultInterval = 15 * time.Minute
const DefaultURLs = "https://www.baidu.com,https://cn.bing.com"

type Config struct {
	Path               string
	URLs               []string
	ProbeTimeout       time.Duration
	Attempts           int
	initialOptions     Overrides
	initialPath        string
	Username, Password string
	Interval, Timeout  time.Duration
	MaxDays            int
	Level              string
}

// nil 表示未传入，空字符串仍是一次显式覆盖。
type Overrides struct {
	Username, Password           *string
	Interval, Timeout            *string
	Level, MaxDays               *string
	URLs, ProbeTimeout, Attempts *string
}

func (c Config) BackoffCap() time.Duration {
	limit := c.Interval / 10 * 9
	return min(limit, 5*time.Minute)
}

func UserDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return "", errors.New("无法定位用户主目录，请用 -c 指定配置文件")
	}
	return filepath.Join(home, ".szu_net"), nil
}

func defaultFields() map[string]string {
	return map[string]string{
		"network.urls": DefaultURLs, "network.timeout": "2s", "network.attempts": "1",
		"login.interval": "0", "login.timeout": "10s",
		"log.max_days": strconv.Itoa(platform.DefaultLogDays()), "log.level": "info",
	}
}

func defaultYAML() []byte {
	d := defaultFields()
	return []byte(fmt.Sprintf(`username: ""
password: ""

login:
  # 0 仅登录一次，后台监测间隔至少 5 分钟。
  interval: %s
  timeout: %s

network:
  # 可增删 HTTPS 地址，至少保留一个。
  urls:
    - %s
  # 单个网站的检测超时时间。
  timeout: %s
  attempts: %s

log:
  level: %s
  max_days: %s
`, d["login.interval"], d["login.timeout"], strings.ReplaceAll(d["network.urls"], ",", "\n    - "), d["network.timeout"], d["network.attempts"], d["log.level"], d["log.max_days"]))
}

func EnsureDefault() (bool, error) {
	dir, e := UserDir()
	if e != nil {
		return false, e
	}
	if e = os.MkdirAll(dir, 0700); e != nil {
		return false, e
	}
	if info, e := os.Lstat(dir); e != nil || !info.IsDir() {
		return false, errors.New("配置目录不可用")
	}
	path := filepath.Join(dir, "config.yaml")
	if _, e = os.Lstat(path); e == nil || !os.IsNotExist(e) {
		return false, e
	}
	return writeConfig(path, defaultYAML(), false)
}

func Load(path string, o Overrides) (Config, error) {
	return load(path, o, false, true)
}

// LoadAndSave 校验所有选项后，将显式指定的字段一起写回已有配置。
func LoadAndSave(path string, o Overrides) (Config, error) {
	return load(path, o, true, true)
}

// StopMonitoring 允许在凭据被清除或首次登录尚未成功时关闭监测。
func StopMonitoring(path string, o Overrides) (Config, error) { return load(path, o, true, false) }

func LoadStatus(path string) (Config, error) { return load(path, Overrides{}, false, false) }

var ErrIncomplete = errors.New("配置尚未写完整")

// Reload 区分明确清空凭据和编辑器截空、只写完部分字段的情况。
func Reload(path string) (Config, error) {
	fields := map[string]string{}
	if _, _, err := readFile(path, fields); err != nil {
		return Config{}, err
	}
	u, hasU := fields["username"]
	pw, hasP := fields["password"]
	if !hasU || !hasP {
		return Config{}, ErrIncomplete
	}
	if strings.TrimSpace(u) == "" || pw == "" {
		return Config{}, ErrMissingCredentials
	}
	if _, ok := fields["login.interval"]; !ok {
		return Config{}, ErrIncomplete
	}
	return validate(path, fields, Overrides{})
}

func load(path string, o Overrides, save, requireCredentials bool) (Config, error) {
	fields := map[string]string{}
	useDefault := path == ""
	path, doc, err := readFile(path, fields)
	if err != nil {
		return Config{}, err
	}
	initial := useDefault && save && requireCredentials && fields["username"] == "" && fields["password"] == ""
	c, err := validate(path, fields, o)
	if err != nil {
		return Config{}, err
	}
	if requireCredentials && (strings.TrimSpace(c.Username) == "" || c.Password == "") {
		return Config{}, fmt.Errorf("%s: %w", path, ErrMissingCredentials)
	}
	if doc == nil {
		c.initialPath, c.initialOptions = path, o
	} else if initial {
		c.initialPath = path
		c.initialOptions = Overrides{Username: o.Username, Password: o.Password}
		o.Username, o.Password = nil, nil
	}
	if save && doc != nil && o != (Overrides{}) {
		if err := saveOptions(path, doc, o, false); err != nil {
			return Config{}, fmt.Errorf("无法保存配置: %w", err)
		}
	}
	return c, nil
}

func validate(path string, fields map[string]string, o Overrides) (Config, error) {
	c := Config{Path: path}
	var err error
	defaults := defaultFields()
	for k, v := range o.fields() {
		if v == nil {
			continue
		}
		if resetField(k, *v) {
			delete(fields, k)
		} else {
			fields[k] = *v
		}
	}
	for k, v := range defaults {
		if _, ok := fields[k]; !ok {
			fields[k] = v
		}
	}
	c.Username, c.Password, c.Level = fields["username"], fields["password"], fields["log.level"]
	c.Timeout, err = time.ParseDuration(fields["login.timeout"])
	if err != nil || c.Timeout <= 0 {
		return Config{}, fmt.Errorf("%s: login.timeout 必须是正时长，例如 10s", path)
	}

	if raw, ok := fields["login.interval"]; ok {
		c.Interval, err = time.ParseDuration(raw)
		if err != nil || c.Interval < 0 || c.Interval > 0 && c.Interval < 5*time.Minute {
			return Config{}, fmt.Errorf("%s: login.interval 应为 0 或至少 5m", path)
		}
	}
	c.URLs = strings.Split(fields["network.urls"], ",")
	for _, addr := range c.URLs {
		u, e := url.Parse(addr)
		if e != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
			return Config{}, errors.New("network.urls 需要无凭据的 HTTPS 地址")
		}
	}
	c.ProbeTimeout, err = time.ParseDuration(fields["network.timeout"])
	if err != nil || c.ProbeTimeout <= 0 {
		return Config{}, errors.New("network.timeout 须为正时长")
	}
	c.Attempts, err = strconv.Atoi(fields["network.attempts"])
	if err != nil || c.Attempts < 1 || c.Attempts > 10 {
		return Config{}, errors.New("network.attempts 应为 1 到 10")
	}
	c.MaxDays, err = strconv.Atoi(fields["log.max_days"])
	if err != nil || c.MaxDays <= 0 {
		return Config{}, fmt.Errorf("%s: log.max_days 必须为正整数", path)
	}
	switch c.Level {
	case "debug", "info", "warn", "error":
		return c, nil
	default:
		return Config{}, fmt.Errorf("%s: log.level 应为 debug、info、warn 或 error", path)
	}
}

// SaveInitial 在门户确认登录后补齐默认配置中的空凭据。
func (c *Config) SaveInitial() (bool, error) {
	path := c.initialPath
	if path == "" {
		return false, nil
	}
	c.initialPath = ""
	dir := filepath.Dir(path)
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return false, errors.New("配置目录不可用")
	}
	fields := map[string]string{}
	if _, e := os.Stat(path); e == nil {
		_, doc, e := readFile(path, fields)
		if e != nil {
			return false, e
		}
		if fields["username"] != "" || fields["password"] != "" {
			return false, nil
		}
		return true, saveOptions(path, doc, c.initialOptions, false)
	}
	var initial yaml.Node
	if err := yaml.Unmarshal(defaultYAML(), &initial); err != nil {
		return false, err
	}
	applyOptions(initial.Content[0], c.initialOptions)
	data, err := yaml.Marshal(&initial)
	if err != nil {
		return false, errors.New("无法编码凭据")
	}

	return writeConfig(path, data, false)
}

func writeConfig(path string, data []byte, replace bool) (bool, error) {
	dir := filepath.Dir(path)
	// 先写完权限为 0600 的临时文件，再用硬链接发布，避免并发覆盖或读到半份配置。
	tmp, err := os.CreateTemp(dir, ".config-*")
	if err != nil {
		return false, err
	}
	defer os.Remove(tmp.Name())
	_, writeErr := tmp.Write(data)
	if err := errors.Join(writeErr, tmp.Close()); err != nil {
		return false, err
	}
	if replace {
		err := replaceConfig(tmp.Name(), path)
		return err == nil, err
	}
	if err := os.Link(tmp.Name(), path); err != nil {
		if errors.Is(err, os.ErrExist) {
			// 只有普通文件才可能是另一进程并发保存的配置。
			if info, statErr := os.Lstat(path); statErr == nil && info.Mode().IsRegular() {
				return false, nil
			}
		}
		return false, err
	}
	return true, nil
}

func ClearCredentials(path string) error {
	path, doc, err := readFile(path, map[string]string{})
	if err != nil || doc == nil {
		return err
	}
	return saveOptions(path, doc, Overrides{}, true)
}

func (o Overrides) fields() map[string]*string {
	return map[string]*string{
		"username": o.Username, "password": o.Password,
		"login.interval": o.Interval, "login.timeout": o.Timeout,
		"network.urls": o.URLs, "network.timeout": o.ProbeTimeout, "network.attempts": o.Attempts,
		"log.level": o.Level, "log.max_days": o.MaxDays,
	}
}

func isZero(raw string) bool {
	d, err := time.ParseDuration(raw)
	return err == nil && d == 0
}

func resetField(name, raw string) bool {
	if raw == "default" && name != "username" && name != "password" {
		return true
	}
	switch name {
	case "login.interval", "login.timeout", "network.timeout":
		return isZero(raw)
	case "log.max_days", "network.attempts":
		return raw == "0"
	}
	return false
}
