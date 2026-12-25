package config

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"szu-net/internal/platform"
)

const DefaultInterval = 10 * time.Minute
const DefaultURLs = "https://www.baidu.com,https://cn.bing.com,https://www.taobao.com"

type Config struct {
	Path                            string
	URLs                            []string
	ProbeTimeout                    time.Duration
	Attempts                        int
	initialOptions                  Overrides
	initialPath                     string
	Username, Password              string
	Interval, Timeout, RetryTimeout time.Duration
	MaxDays                         int
	Level                           string
}

// nil 表示未传入，空字符串仍是一次显式覆盖。
type Overrides struct {
	Username, Password              *string
	Interval, Timeout, RetryTimeout *string
	Level, MaxDays                  *string
	URLs, ProbeTimeout, Attempts    *string
}

func (c Config) BackoffCap() time.Duration {
	limit := c.Interval / 10 * 9
	if c.RetryTimeout > 0 {
		return min(limit, c.RetryTimeout)
	}
	return min(limit, 5*time.Minute)
}

func UserDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return "", errors.New("无法定位用户主目录，请用 -c 指定配置文件")
	}
	return filepath.Join(home, ".szu_net"), nil
}

func Load(path string, o Overrides) (Config, error) {
	return load(path, o, false)
}

// LoadAndSave 校验所有选项后，将显式指定的字段一起写回已有配置。
func LoadAndSave(path string, o Overrides) (Config, error) {
	return load(path, o, true)
}

func load(path string, o Overrides, save bool) (Config, error) {
	var c Config
	defaults := map[string]string{
		"network.urls": DefaultURLs, "network.timeout": "5s", "network.attempts": "1",
		"login.timeout": "10s", "login.retry_timeout": "0",
		"log.max_days": strconv.Itoa(platform.DefaultLogDays()), "log.level": "info",
	}
	fields := map[string]string{}
	path, doc, err := readFile(path, fields)
	if err != nil {
		return Config{}, err
	}
	c.Path = path
	if doc == nil {
		c.initialPath = path
		c.initialOptions = o
	}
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
	if strings.TrimSpace(c.Username) == "" || c.Password == "" {
		return Config{}, fmt.Errorf("%s: username 和 password 均不能为空", path)
	}
	c.Timeout, err = time.ParseDuration(fields["login.timeout"])
	if err != nil || c.Timeout <= 0 {
		return Config{}, fmt.Errorf("%s: login.timeout 必须是正时长，例如 10s", path)
	}
	c.Interval = DefaultInterval
	if raw, ok := fields["login.interval"]; ok {
		c.Interval, err = time.ParseDuration(raw)
		if err != nil || c.Interval < 0 || c.Interval > 0 && c.Interval < 30*time.Second {
			return Config{}, fmt.Errorf("%s: login.interval 应为 0 或至少 30s", path)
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
	c.RetryTimeout, err = time.ParseDuration(fields["login.retry_timeout"])
	if err != nil || c.RetryTimeout != 0 && c.RetryTimeout < time.Second {
		return Config{}, fmt.Errorf("%s: login.retry_timeout 应为 0 或至少 1s", path)
	}
	c.MaxDays, err = strconv.Atoi(fields["log.max_days"])
	if err != nil || c.MaxDays <= 0 {
		return Config{}, fmt.Errorf("%s: log.max_days 必须为正整数", path)
	}
	switch c.Level {
	case "debug", "info", "warn", "error":
		if save && doc != nil && o != (Overrides{}) {
			if err := saveOptions(path, doc, o, false); err != nil {
				return Config{}, fmt.Errorf("无法保存配置: %w", err)
			}
		}
		return c, nil
	default:
		return Config{}, fmt.Errorf("%s: log.level 应为 debug、info、warn 或 error", path)
	}
}

// SaveInitial 只在默认配置启动时缺失且门户确认登录后调用一次。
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
	initial := &yaml.Node{Kind: yaml.MappingNode}
	applyOptions(initial, c.initialOptions)
	data, err := yaml.Marshal(initial)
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
		err := os.Rename(tmp.Name(), path)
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

var lineNumber = regexp.MustCompile(`line [0-9]+`)

func read(r io.Reader, fields map[string]string, doc *yaml.Node) error {
	dec := yaml.NewDecoder(r)
	if err := dec.Decode(doc); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		position := lineNumber.FindString(err.Error())
		if position == "" {
			position = "文件开头"
		}
		return fmt.Errorf("YAML 解析失败 (%s)，请检查编码及缩进", position)
	}
	if err := mapping(doc.Content[0], "", fields); err != nil {
		return err
	}
	if err := dec.Decode(new(yaml.Node)); err != io.EOF {
		return errors.New("第 2 个 YAML 文档无效，只允许一个文档")
	}
	return nil
}

// 仅取标量原文，避免账号前导零丢失，错误中不回显配置内容。
func mapping(n *yaml.Node, prefix string, fields map[string]string) error {
	if n.Kind != yaml.MappingNode {
		return fmt.Errorf("第 %d 行需要键值映射", n.Line)
	}
	seen := make(map[string]bool)
	for i := 0; i < len(n.Content); i += 2 {
		key, value := n.Content[i], n.Content[i+1]
		if key.Tag != "!!str" || strings.Contains(key.Value, ".") {
			return fmt.Errorf("第 %d 行字段名无效", key.Line)
		}
		name := prefix + key.Value
		if seen[name] {
			return fmt.Errorf("第 %d 行字段重复", key.Line)
		}
		seen[name] = true
		switch name {
		case "network", "login", "log":
			if err := mapping(value, name+".", fields); err != nil {
				return err
			}
		case "network.urls":
			if value.Kind != yaml.SequenceNode || len(value.Content) == 0 {
				return errors.New("network.urls 需要非空列表")
			}
			var list []string
			for _, item := range value.Content {
				if item.Kind != yaml.ScalarNode || strings.Contains(item.Value, ",") {
					return errors.New("network.urls 地址格式错误")
				}
				list = append(list, item.Value)
			}
			fields[name] = strings.Join(list, ",")
		case "network.timeout", "network.attempts", "username", "password", "login.interval", "login.timeout", "login.retry_timeout", "log.level", "log.max_days":
			if value.Kind != yaml.ScalarNode || value.Tag == "!!null" || name == "log.max_days" && value.Tag != "!!int" {
				return fmt.Errorf("第 %d 行 %s 类型错误", value.Line, name)
			}
			fields[name] = value.Value
		case "login.retry":
			return fmt.Errorf("第 %d 行 login.retry 已改为 login.retry_timeout，请使用时长，例如 5m", key.Line)
		default:
			return fmt.Errorf("第 %d 行存在未知字段", key.Line)
		}
	}
	return nil
}

func keyIndex(n *yaml.Node, key string) int {
	for i := 0; i < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return i
		}
	}
	return -1
}

func readFile(path string, fields map[string]string) (string, *yaml.Node, error) {
	explicit := path != ""
	if !explicit {
		dir, err := UserDir()
		if err != nil {
			return "", nil, err
		}
		path = filepath.Join(dir, "config.yaml")
	}
	f, err := os.Open(path)
	if !explicit && errors.Is(err, os.ErrNotExist) {
		return path, nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	defer f.Close()
	var doc yaml.Node
	if err := read(f, fields, &doc); err != nil {
		return "", nil, fmt.Errorf("%s: %w", path, err)
	}
	return path, &doc, nil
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
		"login.interval": o.Interval, "login.timeout": o.Timeout, "login.retry_timeout": o.RetryTimeout,
		"network.urls": o.URLs, "network.timeout": o.ProbeTimeout, "network.attempts": o.Attempts,
		"log.level": o.Level, "log.max_days": o.MaxDays,
	}
}

func isZero(raw string) bool {
	d, err := time.ParseDuration(raw)
	return err == nil && d == 0
}

func scalar(value string) *yaml.Node {
	n := new(yaml.Node)
	n.SetString(value)
	return n
}

// 空值删除字段，未传入的字段由调用方跳过。
func update(n *yaml.Node, key, value string) bool {
	i := keyIndex(n, key)
	if value == "" {
		if i < 0 {
			return false
		}
		n.Content = append(n.Content[:i], n.Content[i+2:]...)
		return true
	} else if i < 0 {
		n.Content = append(n.Content, scalar(key), scalar(value))
		i = len(n.Content) - 2
	} else {
		v := n.Content[i+1]
		if v.Value == value {
			return false
		}
		v.SetString(value)
	}
	if key == "urls" {
		list := &yaml.Node{Kind: yaml.SequenceNode}
		for _, addr := range strings.Split(value, ",") {
			list.Content = append(list.Content, scalar(addr))
		}
		n.Content[i+1] = list
	}
	if key == "max_days" || key == "attempts" {
		n.Content[i+1].Tag = "!!int"
	}
	return true
}

func resetField(name, raw string) bool {
	switch name {
	case "network.urls", "log.level":
		return raw == "default"
	case "login.timeout", "login.retry_timeout", "network.timeout":
		return isZero(raw)
	case "log.max_days", "network.attempts":
		return raw == "0"
	}
	return false
}

func applyOptions(root *yaml.Node, o Overrides) bool {
	changed := false
	fields := o.fields()
	for _, name := range []string{"username", "password", "login.interval", "login.timeout", "login.retry_timeout", "log.level", "log.max_days", "network.urls", "network.timeout", "network.attempts"} {
		v := fields[name]
		if v == nil {
			continue
		}
		raw := *v
		parent := root
		section, key, nested := strings.Cut(name, ".")
		if !nested {
			key = name
		} else {
			if resetField(name, raw) {
				raw = ""
			}
			i := keyIndex(root, section)
			if i < 0 {
				if raw == "" {
					continue
				}
				parent = &yaml.Node{Kind: yaml.MappingNode}
				root.Content = append(root.Content, scalar(section), parent)
			} else {
				parent = root.Content[i+1]
			}
		}
		if update(parent, key, raw) {
			changed = true
		}
	}
	return changed
}

func saveOptions(path string, doc *yaml.Node, o Overrides, clear bool) error {
	if len(doc.Content) == 0 {
		doc.Content = []*yaml.Node{{Kind: yaml.MappingNode}}
	}
	if clear {
		empty := ""
		o = Overrides{Username: &empty, Password: &empty}
	}
	if !applyOptions(doc.Content[0], o) {
		return nil
	}
	data, err := yaml.Marshal(doc)
	if err != nil {
		return errors.New("无法编码配置")
	}
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	_, err = writeConfig(target, data, true)
	return err
}
