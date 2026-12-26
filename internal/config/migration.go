package config

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

const CurrentVersion = 3

// 在解析树上逐级转换，保留标量原文、注释和未显式设置的默认值。
func migrate(root *yaml.Node) (bool, error) {
	if root.Kind != yaml.MappingNode {
		return false, fmt.Errorf("第 %d 行需要键值映射", root.Line)
	}
	version := 1
	index := keyIndex(root, "config_version")
	if index >= 0 {
		n := root.Content[index+1]
		v, err := strconv.Atoi(n.Value)
		if n.Kind != yaml.ScalarNode || n.Tag != "!!int" || err != nil || v < 1 || strconv.Itoa(v) != n.Value {
			return false, errors.New("config_version 应为正整数")
		}
		if v > CurrentVersion {
			return false, fmt.Errorf("不支持更高的 config_version，最高支持 %d", CurrentVersion)
		}
		version = v
	}
	if version == CurrentVersion {
		return false, nil
	}
	for ; version < CurrentVersion; version++ {
		switch version {
		case 1:
			if err := nestLegacyFields(root); err != nil {
				return false, err
			}
		case 2:
			if err := removeRetryTimeout(root); err != nil {
				return false, err
			}
		default:
			return false, fmt.Errorf("缺少从配置版本 %d 开始的迁移规则", version)
		}
	}
	node := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.Itoa(CurrentVersion)}
	if i := keyIndex(root, "config_version"); i >= 0 {
		root.Content[i+1] = node
	} else {
		root.Content = append([]*yaml.Node{scalar("config_version"), node}, root.Content...)
	}
	return true, nil
}

func nestLegacyFields(root *yaml.Node) error {
	for _, field := range []struct{ old, section, key string }{
		{"interval", "login", "interval"}, {"timeout", "login", "timeout"},
		{"log_level", "log", "level"}, {"log_max_days", "log", "max_days"},
	} {
		i := keyIndex(root, field.old)
		if i < 0 {
			continue
		}
		k, v := root.Content[i], root.Content[i+1]
		j := keyIndex(root, field.section)
		if j < 0 {
			j = len(root.Content)
			root.Content = append(root.Content, scalar(field.section), &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"})
		}
		section := root.Content[j+1]
		if section.Kind != yaml.MappingNode || keyIndex(section, field.key) >= 0 {
			return fmt.Errorf("第 %d 行 %s 与 %s 配置冲突，无法迁移", k.Line, field.old, field.section)
		}
		k.Value = field.key
		section.Content = append(section.Content, k, v)
		root.Content = append(root.Content[:i], root.Content[i+2:]...)
	}

	return nil
}

func removeRetryTimeout(root *yaml.Node) error {
	j := keyIndex(root, "login")
	if j < 0 || root.Content[j+1].Kind != yaml.MappingNode {
		return nil
	}
	login := root.Content[j+1]
	i := keyIndex(login, "retry_timeout")
	if i < 0 {
		return nil
	}
	if login.Content[i+1].Kind != yaml.ScalarNode {
		return fmt.Errorf("第 %d 行 login.retry_timeout 类型错误，无法安全移除", login.Content[i].Line)
	}
	login.Content = append(login.Content[:i], login.Content[i+2:]...)
	return nil
}

// Check 只读检查。仅在需要升级格式时返回新版文件内容。
func Check(path string) ([]byte, error) {
	fields := map[string]string{}
	name, doc, err := readFile(path, fields)
	if err != nil || doc == nil {
		return nil, err
	}
	if _, err = validate(name, fields, Overrides{}); err != nil {
		return nil, err
	}
	if (strings.TrimSpace(fields["username"]) == "") != (fields["password"] == "") {
		return nil, ErrMissingCredentials
	}
	if !doc.migrated {
		return nil, nil
	}
	data, err := yaml.Marshal(&doc.Node)
	if err != nil {
		return nil, errors.New("无法编码迁移后的配置")
	}
	// 序列化后再次比对有效字段，避免 YAML 标量转换改变凭据或设置。
	roundTrip := map[string]string{}
	var checked document
	if err := read(bytes.NewReader(data), roundTrip, &checked); err != nil {
		return nil, err
	}
	if _, err := validate(name, roundTrip, Overrides{}); err != nil {
		return nil, err
	}
	if checked.migrated || !maps.Equal(fields, roundTrip) {
		return nil, errors.New("迁移前后配置不一致，无法安全转换")
	}
	return data, nil
}

// Install 将已校验的副本原子替换到目标路径。
func Install(path string, data []byte) error {
	_, err := writeConfig(path, data, true)
	return err
}
