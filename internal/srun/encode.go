package srun

import (
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"strings"
)

var alphabet = base64.NewEncoding("LVoJPiCN2R8G90yg+hmFHuacZ1OWMnrsSTXkYpUq/3dlbfKwv6xztjI7DeBE45QA")

type userInfo struct {
	Username string `json:"username"`
	Password string `json:"password"`
	IP       string `json:"ip"`
	ACID     string `json:"acid"`
	EncVer   string `json:"enc_ver"`
}

func loginParams(username, password, ip, challenge string) (url.Values, error) {
	mac := hmac.New(md5.New, []byte(challenge))
	mac.Write([]byte(password))
	digest := hex.EncodeToString(mac.Sum(nil))
	data, err := json.Marshal(userInfo{username, password, ip, acID, "srun_bx1"})
	if err != nil {
		return nil, err
	}
	info := "{SRBX1}" + alphabet.EncodeToString(encode(data, challenge))
	const n, typ = "200", "1"
	check := sha1.Sum([]byte(challenge + strings.Join([]string{username, digest, acID, ip, n, typ, info}, challenge)))
	return url.Values{
		"action": {"login"}, "ac_id": {acID}, "n": {n}, "type": {typ},
		"username": {username}, "ip": {ip},
		"password": {"{MD5}" + digest}, "info": {info},
		"chksum": {hex.EncodeToString(check[:])}, "callback": {callback},
	}, nil
}

// 沿用旧版 utils/userInfo.go 的字节序、末尾长度字和 uint32 回绕规则。
func encode(data []byte, challenge string) []byte {
	v := make([]uint32, (len(data)+3)/4+1)
	for i, b := range data {
		v[i/4] |= uint32(b) << (8 * (i % 4))
	}
	v[len(v)-1] = uint32(len(data))
	var key [4]uint32
	for i := 0; i < min(len(challenge), 16); i++ {
		key[i/4] |= uint32(challenge[i]) << (8 * (i % 4))
	}
	var sum uint32
	z := v[len(v)-1]
	for range 6 + 52/len(v) {
		sum += 0x9e3779b9
		e := (sum >> 2) & 3
		for i := range v {
			y := v[(i+1)%len(v)]
			m := z>>5 ^ y<<2
			m += y>>3 ^ z<<4 ^ (sum ^ y)
			m += key[uint32(i)&3^e] ^ z
			v[i] += m
			z = v[i]
		}
	}
	out := make([]byte, len(v)*4)
	for i, word := range v {
		binary.LittleEndian.PutUint32(out[i*4:], word)
	}
	return out
}
