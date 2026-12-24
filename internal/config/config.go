package config

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

type Config struct {
	initialPath                     string
	Username, Password              string
	Interval, Timeout, RetryTimeout time.Duration
	MaxDays                         int
	Level                           string
}

// nil 表示未传入，空字符串仍是一次显式覆盖。
type Overrides struct{ Username, Password, Interval, Timeout, RetryTimeout *string }

func UserDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return "", errors.New("无法定位用户主目录，请用 -c 指定配置文件")
	}
	return filepath.Join(home, ".szu_net"), nil
}

func Load(path string, o Overrides) (Config, error) {
	explicit := path != ""
	if !explicit {
		dir, err := UserDir()
		if err != nil {
			return Config{}, err
		}
		path = filepath.Join(dir, "config.yaml")
	}
	fields := map[string]string{"login.timeout": "10s", "login.retry_timeout": "0", "log.max_days": "7", "log.level": "info"}
	var c Config
	f, err := os.Open(path)
	if err == nil {
		defer f.Close()
		if err = read(f, fields); err != nil {
			return Config{}, fmt.Errorf("%s: %w", path, err)
		}
	} else if explicit || !errors.Is(err, os.ErrNotExist) {
		return Config{}, err
	} else {
		c.initialPath = path
	}
	for k, v := range map[string]*string{
		"username": o.Username, "password": o.Password,
		"login.interval": o.Interval, "login.timeout": o.Timeout,
		"login.retry_timeout": o.RetryTimeout,
	} {
		if v != nil {
			fields[k] = *v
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
	if raw, ok := fields["login.interval"]; ok {
		c.Interval, err = time.ParseDuration(raw)
		// 只有命令行显式传零时才临时关闭定时检查。
		if err != nil || c.Interval < 0 || (c.Interval == 0 && o.Interval == nil) {
			return Config{}, fmt.Errorf("%s: login.interval 须为正时长，例如 5m，命令行可用 -t 0m 临时单次登录", path)
		}
	}
	c.RetryTimeout, err = time.ParseDuration(fields["login.retry_timeout"])
	if err != nil || c.RetryTimeout < 0 {
		return Config{}, fmt.Errorf("%s: login.retry_timeout 应为非负时长，例如 0、5m", path)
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
	data, err := yaml.Marshal(struct{ Username, Password string }{c.Username, c.Password})
	if err != nil {
		return false, errors.New("无法编码凭据")
	}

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
	if err := os.Link(tmp.Name(), path); err != nil {
		if errors.Is(err, os.ErrExist) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

var lineNumber = regexp.MustCompile(`line [0-9]+`)

func read(r io.Reader, fields map[string]string) error {
	dec := yaml.NewDecoder(r)
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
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
	if err := dec.Decode(&doc); err != io.EOF {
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
		case "login", "log":
			if err := mapping(value, name+".", fields); err != nil {
				return err
			}
		case "username", "password", "login.interval", "login.timeout", "login.retry_timeout", "log.level", "log.max_days":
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
