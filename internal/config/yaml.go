package config

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v3"
)

var lineNumber = regexp.MustCompile(`line [0-9]+`)

type document struct {
	yaml.Node
	migrated bool
}

func read(r io.Reader, fields map[string]string, doc *document) error {
	dec := yaml.NewDecoder(r)
	if err := dec.Decode(&doc.Node); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		position := lineNumber.FindString(err.Error())
		if position == "" {
			position = "文件开头"
		}
		return fmt.Errorf("YAML 解析失败 (%s)，请检查编码及缩进", position)
	}
	changed, err := migrate(doc.Content[0])
	if err != nil {
		return err
	}
	doc.migrated = changed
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
		if value.Kind == yaml.ScalarNode && value.Value == "default" && name != "username" && name != "password" {
			switch name {
			case "login.interval":
				fields[name] = "0"
				continue
			case "login.timeout", "network.urls", "network.timeout", "network.attempts", "log.max_days", "log.level":
				continue
			}
		}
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
		case "network.timeout", "network.attempts", "username", "password", "login.interval", "login.timeout", "log.level", "log.max_days":
			if value.Kind != yaml.ScalarNode || value.Tag == "!!null" || name == "log.max_days" && value.Tag != "!!int" {
				return fmt.Errorf("第 %d 行 %s 类型错误", value.Line, name)
			}
			fields[name] = value.Value
		case "config_version":
			continue
		case "login.retry":
			return fmt.Errorf("第 %d 行 login.retry 已停用，请删除该项", key.Line)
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

func readFile(path string, fields map[string]string) (string, *document, error) {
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
	var doc document
	if err := read(f, fields, &doc); err != nil {
		return "", nil, fmt.Errorf("%s: %w", path, err)
	}
	if len(doc.Content) == 0 {
		doc.Kind = yaml.DocumentNode
		doc.Content = []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}
		if _, err := migrate(doc.Content[0]); err != nil {
			return "", nil, err
		}
	}
	return path, &doc, nil
}

func scalar(value string) *yaml.Node {
	n := new(yaml.Node)
	n.SetString(value)
	return n
}

// 清除凭据时保留空字段。
func update(n *yaml.Node, key, value string) bool {
	i := keyIndex(n, key)
	if i < 0 {
		n.Content = append(n.Content, scalar(key), scalar(value))
		i = len(n.Content) - 2
	} else {
		v := n.Content[i+1]
		if v.Value == value {
			return false
		}
		v.SetString(value)
	}
	if key == "username" || key == "password" {
		n.Content[i+1].Style = yaml.DoubleQuotedStyle
		return true
	}
	if value == "default" {
		n.Content[i+1] = scalar(value)
		return true
	}
	if key == "urls" {
		list := &yaml.Node{Kind: yaml.SequenceNode}
		for _, addr := range strings.Split(value, ",") {
			list.Content = append(list.Content, scalar(addr))
		}
		n.Content[i+1] = list
	}
	if key == "max_days" || key == "attempts" || key == "interval" && value == "0" {
		n.Content[i+1].Tag = "!!int"
	}
	return true
}

func applyOptions(root *yaml.Node, o Overrides) bool {
	changed := false
	fields := o.fields()
	for _, name := range []string{"username", "password", "login.interval", "login.timeout", "log.level", "log.max_days", "network.urls", "network.timeout", "network.attempts"} {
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
				raw = defaultFields()[name]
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

func saveOptions(path string, doc *document, o Overrides, clear bool) error {
	if clear {
		empty := ""
		o = Overrides{Username: &empty, Password: &empty}
	}
	if !applyOptions(doc.Content[0], o) {
		return nil
	}
	data, err := yaml.Marshal(&doc.Node)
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
