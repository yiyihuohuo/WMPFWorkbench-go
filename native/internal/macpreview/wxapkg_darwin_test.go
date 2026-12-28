package macpreview

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/sha1"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wmpfworkbench/internal/dynamic"
)

func buildTestWxapkg(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	type item struct {
		name string
		data []byte
	}
	var list []item
	for k, v := range files {
		list = append(list, item{name: k, data: v})
	}
	// Compute index length: 4B count + per entry (4B nameLen + name + 4B offset + 4B size)
	indexLen := uint32(4)
	bodyLen := uint32(0)
	for _, it := range list {
		indexLen += 4 + uint32(len(it.name)) + 8
		bodyLen += uint32(len(it.data))
	}
	var buf bytes.Buffer
	buf.WriteByte(0xBE)
	_ = binary.Write(&buf, binary.BigEndian, uint32(0))
	_ = binary.Write(&buf, binary.BigEndian, indexLen)
	_ = binary.Write(&buf, binary.BigEndian, bodyLen)
	buf.WriteByte(0xED)
	_ = binary.Write(&buf, binary.BigEndian, uint32(len(list)))
	offset := uint32(14) + indexLen
	for _, it := range list {
		_ = binary.Write(&buf, binary.BigEndian, uint32(len(it.name)))
		buf.WriteString(it.name)
		_ = binary.Write(&buf, binary.BigEndian, offset)
		_ = binary.Write(&buf, binary.BigEndian, uint32(len(it.data)))
		offset += uint32(len(it.data))
	}
	for _, it := range list {
		buf.Write(it.data)
	}
	return buf.Bytes()
}

func encryptTestWxapkg(t *testing.T, plain []byte, appID string) []byte {
	t.Helper()
	if len(plain) < 1024 {
		pad := make([]byte, 1024-len(plain))
		plain = append(append([]byte(nil), plain...), pad...)
	}
	key, err := pbkdf2.Key(sha1.New, appID, []byte(wxapkgSalt), 1000, 32)
	if err != nil {
		t.Fatal(err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	head := make([]byte, 1024)
	copy(head, plain[:1023])
	encHead := make([]byte, 1024)
	cipher.NewCBCEncrypter(block, []byte(wxapkgIV)).CryptBlocks(encHead, head)
	xorKey := appID[len(appID)-2]
	tail := plain[1023:]
	encTail := make([]byte, len(tail))
	for i, b := range tail {
		encTail[i] = b ^ xorKey
	}
	out := make([]byte, 0, 6+1024+len(encTail))
	out = append(out, []byte(wxapkgMagicHeader)...)
	out = append(out, encHead...)
	out = append(out, encTail...)
	return out
}

func TestUnpackPlainAndEncryptedWxapkgAndAnalyze(t *testing.T) {
	appid := "wx9988776655443322"
	plain := buildTestWxapkg(t, map[string][]byte{
		"/app-config.json": []byte(`{"pages":["pages/index/index.html","pages/pay/pay"],"entryPagePath":"pages/index/index.html","global":{"window":{"navigationBarTitleText":"解包测试"}}}`),
		"/app-service.js":  []byte(strings.Repeat("// pad\n", 180) + `wx.request({ url: "https://unpack.example.test/v1/pay" }); wx.cloud.callFunction({ name: "payOrder" }); const ak = "AKIA5555666677778888";`),
	})

	// 1. Plaintext wxapkg
	tmp := t.TempDir()
	plainPath := filepath.Join(tmp, appid+".wxapkg")
	if err := os.WriteFile(plainPath, plain, 0600); err != nil {
		t.Fatal(err)
	}
	res, err := UnpackWxapkg(plainPath, "", filepath.Join(tmp, "out-plain"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Encrypted || res.FileCount != 2 || !res.HasConfig || res.AppID != appid {
		t.Fatalf("unexpected plain unpack: %+v", res)
	}

	// 2. Encrypted V1MMWX wxapkg
	encPath := filepath.Join(tmp, "encrypted.wxapkg")
	if err := os.WriteFile(encPath, encryptTestWxapkg(t, plain, appid), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := UnpackWxapkg(encPath, "", filepath.Join(tmp, "out-fail-empty")); err == nil {
		t.Fatal("expected error when appid missing for encrypted wxapkg")
	}
	if _, err := UnpackWxapkg(encPath, "wx0000000000000000", filepath.Join(tmp, "out-fail-wrong")); err == nil {
		t.Fatal("expected error when wrong appid given for encrypted wxapkg")
	}
	encRes, err := UnpackWxapkg(encPath, appid, filepath.Join(tmp, "out-enc"))
	if err != nil {
		t.Fatal(err)
	}
	if !encRes.Encrypted || encRes.FileCount != 2 || !encRes.HasConfig {
		t.Fatalf("unexpected encrypted unpack: %+v", encRes)
	}

	// 3. Static API extraction & sensitive scan directly on unpacked app-config.json directory
	analyzed, err := AnalyzeProject(encRes.OutDir, 50, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	if analyzed["appid"] != appid || analyzed["wx_api_urls_total"] != 1 || analyzed["cloud_functions_total"] != 1 || analyzed["page_map_count"] != 2 {
		t.Fatalf("unexpected unpacked analysis: %+v", analyzed)
	}
	dyn := dynamic.New(t.TempDir(), nil)
	rawRules, _ := dyn.ScanRules(map[string]any{"action": "list"})
	rules := rawRules.(map[string]any)["rules"].([]dynamic.ScanRule)
	scanned, err := ScanProject(encRes.OutDir, rules)
	if err != nil || scanned.Summary.High < 1 {
		t.Fatalf("unexpected unpacked scan: %+v %v", scanned, err)
	}
}

func TestUnpackWxapkgRejectsPathTraversal(t *testing.T) {
	bad := buildTestWxapkg(t, map[string][]byte{
		"../escape.txt": []byte("evil"),
	})
	tmp := t.TempDir()
	path := filepath.Join(tmp, "bad.wxapkg")
	if err := os.WriteFile(path, bad, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := UnpackWxapkg(path, "", filepath.Join(tmp, "out")); err == nil {
		t.Fatal("accepted path traversal entry")
	}
}

func TestUnpackWxapkgFilesMergeAndFormat(t *testing.T) {
	tmp := t.TempDir()
	appid := "wx1122334455667788"
	minified := strings.Repeat("var a=1;function f(){return 'https://api.example.com/v1/test';}", 6)
	mainPkg := buildTestWxapkg(t, map[string][]byte{
		"app-config.json": []byte(`{"pages":["pages/index/index.html","sub/detail/index.html"]}`),
		"app-service.js":  []byte(minified),
	})
	subPkg := buildTestWxapkg(t, map[string][]byte{
		"sub/detail/index.js": []byte(`wx.request({url:"https://sub.example.com/item"});`),
	})
	p1 := filepath.Join(tmp, "__APP__.wxapkg")
	p2 := filepath.Join(tmp, "sub.wxapkg")
	if err := os.WriteFile(p1, mainPkg, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p2, subPkg, 0600); err != nil {
		t.Fatal(err)
	}
	res, err := UnpackWxapkgFiles([]string{p1, p2}, appid, filepath.Join(tmp, "merged"), true)
	if err != nil {
		t.Fatal(err)
	}
	if res.FileCount != 3 || !res.HasConfig {
		t.Fatalf("unexpected merged result: %+v", res)
	}
	formattedJS, err := os.ReadFile(filepath.Join(res.OutDir, "app-service.js"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(formattedJS), "\n") < 5 {
		t.Fatalf("expected minified JS to be line-broken, got %q", string(formattedJS))
	}
	formattedJSON, err := os.ReadFile(filepath.Join(res.OutDir, "app-config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(formattedJSON), "\n  ") {
		t.Fatalf("expected pretty-printed JSON, got %q", string(formattedJSON))
	}
}

func TestSplitAppServiceModules(t *testing.T) {
	tmp := t.TempDir()
	bundle := strings.Join([]string{
		`define("pages/home/index.js", function(require, module, exports){ Page({ onTap(){ wx.request({url:"https://split.example.test/home"}); } }); });`,
		`define('utils/auth.js', function(require, module, exports){ module.exports = { token: "AKIA1111222233334444", note: "brace } in string" }; });`,
		`redefine("ignored.js", function(){});`,
		`define("../evil.js", function(){ return 1; });`,
	}, "\n")
	pkg := buildTestWxapkg(t, map[string][]byte{
		"app-config.json": []byte(`{"pages":["pages/home/index.html"]}`),
		"app-service.js":  []byte(bundle),
	})
	pkgPath := filepath.Join(tmp, "__APP__.wxapkg")
	if err := os.WriteFile(pkgPath, pkg, 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := UnpackWxapkgFiles([]string{pkgPath}, "wx1122334455667788", filepath.Join(tmp, "out"), true)
	if err != nil {
		t.Fatal(err)
	}
	if res.SplitModules != 2 {
		t.Fatalf("expected 2 split modules, got %+v", res)
	}
	homeJS, err := os.ReadFile(filepath.Join(res.OutDir, "pages/home/index.js"))
	if err != nil || !strings.Contains(string(homeJS), "https://split.example.test/home") {
		t.Fatalf("unexpected pages/home/index.js: err=%v body=%q", err, string(homeJS))
	}
	authJS, err := os.ReadFile(filepath.Join(res.OutDir, "utils/auth.js"))
	if err != nil || !strings.Contains(string(authJS), "brace } in string") {
		t.Fatalf("unexpected utils/auth.js: err=%v body=%q", err, string(authJS))
	}
	if _, err := os.Stat(filepath.Join(res.OutDir, "evil.js")); err == nil {
		t.Fatal("path traversal define must not be extracted")
	}
}
