package macpreview

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/sha1"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	wxapkgMagicHeader   = "V1MMWX"
	wxapkgSalt          = "saltiest"
	wxapkgIV            = "the iv: 16 bytes"
	wxapkgDefaultXorKey = 0x66
	wxapkgMaxInputBytes = 128 << 20
	wxapkgMaxTotalBytes = 128 << 20
	wxapkgMaxFileBytes  = 16 << 20
	wxapkgMaxFileCount  = 4096
)

var reStrictAppID = regexp.MustCompile(`^wx[0-9a-f]{16}$`)

type UnpackResult struct {
	AppID        string `json:"appid"`
	Encrypted    bool   `json:"encrypted"`
	OutDir       string `json:"out_dir"`
	FileCount    int    `json:"file_count"`
	SplitModules int    `json:"split_modules"`
	TotalBytes   int64  `json:"total_bytes"`
	HasAppJSON   bool   `json:"has_app_json"`
	HasConfig    bool   `json:"has_app_config"`
}

func xorBytesInPlace(buf []byte, key byte) {
	if len(buf) == 0 || key == 0 {
		return
	}
	mask := uint64(key)
	mask |= mask << 8
	mask |= mask << 16
	mask |= mask << 32
	i := 0
	for ; i+8 <= len(buf); i += 8 {
		v := binary.LittleEndian.Uint64(buf[i : i+8])
		binary.LittleEndian.PutUint64(buf[i:i+8], v^mask)
	}
	for ; i < len(buf); i++ {
		buf[i] ^= key
	}
}

// decryptWxapkgInPlace decrypts a V1MMWX buffer in place, eliminating the second
// full-archive heap allocation (cutting peak RAM by >50% for large packages).
func decryptWxapkgInPlace(raw []byte, appID string) ([]byte, bool, error) {
	if len(raw) < 18 {
		return nil, false, errors.New("wxapkg 文件过小或已损坏")
	}
	if raw[0] == 0xBE && raw[13] == 0xED {
		return raw, false, nil
	}
	if len(raw) < 6+1024 || string(raw[:len(wxapkgMagicHeader)]) != wxapkgMagicHeader {
		return nil, false, errors.New("无法识别的 wxapkg 格式（仅支持明文 0xBE..0xED 或 V1MMWX 加密包）")
	}
	if !reStrictAppID.MatchString(appID) {
		return nil, false, errors.New("该 wxapkg 为 V1MMWX 加密包，请提供对应的 wx+16位小写十六进制 AppID")
	}
	key, err := pbkdf2.Key(sha1.New, appID, []byte(wxapkgSalt), 1000, 32)
	if err != nil {
		return nil, false, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, false, err
	}
	var decryptedHead [1024]byte
	cipher.NewCBCDecrypter(block, []byte(wxapkgIV)).CryptBlocks(decryptedHead[:], raw[6:6+1024])
	if decryptedHead[0] != 0xBE || decryptedHead[13] != 0xED {
		return nil, false, errors.New("wxapkg 解密失败，请确认 AppID 与该包匹配")
	}
	xorKey := byte(wxapkgDefaultXorKey)
	if len(appID) >= 2 {
		xorKey = appID[len(appID)-2]
	}
	// Layout: raw[0..5]="V1MMWX", raw[6..1029]=encrypted head (1024B -> 1023B plain),
	// raw[1030..]=XOR tail. Write decryptedHead[:1023] into raw[7..1029] and XOR
	// raw[1030:] in place so raw[7:] is the contiguous plaintext view.
	copy(raw[7:7+1023], decryptedHead[:1023])
	xorBytesInPlace(raw[6+1024:], xorKey)
	out := raw[7:]
	if len(out) < 18 || out[0] != 0xBE || out[13] != 0xED {
		return nil, false, errors.New("wxapkg 解密失败，请确认 AppID 与该包匹配")
	}
	return out, true, nil
}

// DecryptWxapkgBytes accepts either an already-decrypted wxapkg (0xBE..0xED) or
// a Windows PC V1MMWX-encrypted wxapkg (requiring a valid wx+16-hex AppID).
// It does not mutate the caller's input slice.
func DecryptWxapkgBytes(raw []byte, appID string) ([]byte, bool, error) {
	if len(raw) < 18 {
		return nil, false, errors.New("wxapkg 文件过小或已损坏")
	}
	if raw[0] == 0xBE && raw[13] == 0xED {
		return raw, false, nil
	}
	buf := make([]byte, len(raw))
	copy(buf, raw)
	return decryptWxapkgInPlace(buf, appID)
}

// UnpackWxapkg decrypts (if needed) and extracts a local .wxapkg archive into
// outDir with strict path-traversal and size-budget enforcement.
func UnpackWxapkg(inputFile, appID, outDir string) (UnpackResult, error) {
	return UnpackWxapkgFiles([]string{inputFile}, appID, outDir, false)
}

// UnpackWxapkgFiles decrypts and merges one or more .wxapkg files (e.g. main
// package + subpackages) into outDir under *os.Root. When formatCode is true,
// minified .js/.json files are lightly line-broken in pure Go (never executed).
func UnpackWxapkgFiles(inputFiles []string, appID, outDir string, formatCode bool) (UnpackResult, error) {
	if len(inputFiles) == 0 || len(inputFiles) > 32 {
		return UnpackResult{}, errors.New("需要 1 到 32 个 .wxapkg 文件")
	}
	if err := os.MkdirAll(outDir, 0700); err != nil {
		return UnpackResult{}, err
	}
	root, err := os.OpenRoot(outDir)
	if err != nil {
		return UnpackResult{}, err
	}
	defer root.Close()

	var total int64
	totalFiles := 0
	splitCount := 0
	anyEncrypted := false
	hasAppJSON, hasConfig := false, false
	writtenFiles := map[string]bool{}
	var appServiceBlobs [][]byte
	copyBuf := make([]byte, 64*1024)
	trimmedAppID := strings.TrimSpace(appID)

	for _, inputFile := range inputFiles {
		info, err := os.Stat(inputFile)
		if err != nil {
			return UnpackResult{}, err
		}
		if !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > wxapkgMaxInputBytes {
			return UnpackResult{}, errors.New("wxapkg 文件无效或超过 128 MiB 上限")
		}
		raw, err := os.ReadFile(inputFile)
		if err != nil {
			return UnpackResult{}, err
		}
		plain, encrypted, err := decryptWxapkgInPlace(raw, trimmedAppID)
		if err != nil {
			return UnpackResult{}, err
		}
		if encrypted {
			anyEncrypted = true
		}
		reader := bytes.NewReader(plain)
		var firstMark byte
		var info1, indexLen, bodyLen uint32
		var lastMark byte
		var fileCount uint32
		for _, field := range []any{&firstMark, &info1, &indexLen, &bodyLen, &lastMark, &fileCount} {
			if err := binary.Read(reader, binary.BigEndian, field); err != nil {
				return UnpackResult{}, errors.New("wxapkg 头部解析失败")
			}
		}
		if firstMark != 0xBE || lastMark != 0xED || fileCount == 0 || fileCount > wxapkgMaxFileCount {
			return UnpackResult{}, fmt.Errorf("wxapkg 文件索引无效（count=%d）", fileCount)
		}
		type entry struct {
			rel    string
			offset uint32
			size   uint32
		}
		entries := make([]entry, 0, fileCount)
		for i := uint32(0); i < fileCount; i++ {
			var nameLen uint32
			if err := binary.Read(reader, binary.BigEndian, &nameLen); err != nil || nameLen == 0 || nameLen > 1024 {
				return UnpackResult{}, errors.New("wxapkg 文件名索引损坏")
			}
			nameBytes := make([]byte, nameLen)
			if _, err := reader.Read(nameBytes); err != nil {
				return UnpackResult{}, errors.New("wxapkg 文件名读取失败")
			}
			var offset, size uint32
			if err := binary.Read(reader, binary.BigEndian, &offset); err != nil {
				return UnpackResult{}, errors.New("wxapkg 偏移读取失败")
			}
			if err := binary.Read(reader, binary.BigEndian, &size); err != nil {
				return UnpackResult{}, errors.New("wxapkg 大小读取失败")
			}
			rel := strings.TrimPrefix(strings.ReplaceAll(string(nameBytes), "\\", "/"), "/")
			if !validRoute(rel) {
				return UnpackResult{}, fmt.Errorf("wxapkg 包含非法路径 · %s", rel)
			}
			if uint64(size) > wxapkgMaxFileBytes || uint64(offset)+uint64(size) > uint64(len(plain)) {
				return UnpackResult{}, fmt.Errorf("wxapkg 文件越界或过大 · %s", rel)
			}
			entries = append(entries, entry{rel: rel, offset: offset, size: size})
		}
		plainReader := bytes.NewReader(plain)
		for _, e := range entries {
			total += int64(e.size)
			if total > wxapkgMaxTotalBytes {
				return UnpackResult{}, errors.New("wxapkg 解包总大小超过 128 MiB 上限")
			}
			if dir := filepath.Dir(filepath.FromSlash(e.rel)); dir != "." {
				if err := mkdirAllRoot(root, filepath.ToSlash(dir)); err != nil {
					return UnpackResult{}, err
				}
			}
			f, err := root.OpenFile(e.rel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
			if err != nil {
				return UnpackResult{}, err
			}
			var werr error
			ext := strings.ToLower(filepath.Ext(e.rel))
			if formatCode && (ext == ".js" || ext == ".json") && e.size > 0 && e.size <= 2<<20 {
				formatted := formatMinifiedCode(ext, plain[e.offset:e.offset+e.size])
				_, werr = f.Write(formatted)
			} else {
				sec := io.NewSectionReader(plainReader, int64(e.offset), int64(e.size))
				_, werr = io.CopyBuffer(f, sec, copyBuf)
			}
			cerr := f.Close()
			if werr != nil {
				return UnpackResult{}, werr
			}
			if cerr != nil {
				return UnpackResult{}, cerr
			}
			totalFiles++
			writtenFiles[e.rel] = true
			if strings.HasSuffix(e.rel, "app-service.js") && e.size > 0 && e.size <= wxapkgMaxFileBytes {
				blob := make([]byte, e.size)
				copy(blob, plain[e.offset:e.offset+e.size])
				appServiceBlobs = append(appServiceBlobs, blob)
			}
			switch e.rel {
			case "app.json":
				hasAppJSON = true
			case "app-config.json":
				hasConfig = true
			}
		}
	}
	// Pure-Go static extraction of define("pages/.../x.js", function(...){...})
	// modules from app-service.js so AnalyzeProject/ScanProject attribute hits
	// to individual page/component files rather than a single giant bundle.
	for _, blob := range appServiceBlobs {
		for _, mod := range splitAppServiceModules(blob) {
			if writtenFiles[mod.rel] || splitCount >= 2048 {
				continue
			}
			if total+int64(len(mod.body)) > wxapkgMaxTotalBytes {
				break
			}
			if dir := filepath.Dir(filepath.FromSlash(mod.rel)); dir != "." {
				if err := mkdirAllRoot(root, filepath.ToSlash(dir)); err != nil {
					continue
				}
			}
			f, err := root.OpenFile(mod.rel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
			if err != nil {
				continue
			}
			body := mod.body
			if formatCode && len(body) <= 2<<20 {
				body = formatMinifiedCode(".js", body)
			}
			_, werr := f.Write(body)
			cerr := f.Close()
			if werr == nil && cerr == nil {
				writtenFiles[mod.rel] = true
				total += int64(len(body))
				totalFiles++
				splitCount++
			}
		}
	}
	resolvedAppID := trimmedAppID
	if resolvedAppID == "" {
		resolvedAppID = detectAppIDFromPath(inputFiles[0])
	}
	if resolvedAppID == "" {
		resolvedAppID = "touristappid"
	}
	// If this is a compiled wxapkg without project.config.json, record AppID metadata
	// cleanly only if project.config.json doesn't already exist.
	if _, err := root.Stat("project.config.json"); errors.Is(err, os.ErrNotExist) {
		meta, _ := json.MarshalIndent(map[string]string{
			"appid":       resolvedAppID,
			"projectname": strings.TrimSuffix(filepath.Base(inputFiles[0]), filepath.Ext(inputFiles[0])),
		}, "", "  ")
		if f, err := root.OpenFile("project.config.json", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600); err == nil {
			_, _ = f.Write(meta)
			_ = f.Close()
		}
	}
	realOut, err := filepath.EvalSymlinks(outDir)
	if err != nil {
		realOut = outDir
	}
	return UnpackResult{
		AppID:        resolvedAppID,
		Encrypted:    anyEncrypted,
		OutDir:       realOut,
		FileCount:    totalFiles,
		SplitModules: splitCount,
		TotalBytes:   total,
		HasAppJSON:   hasAppJSON,
		HasConfig:    hasConfig,
	}, nil
}

type splitModule struct {
	rel  string
	body []byte
}

// splitAppServiceModules lexically extracts `define("path.js", function(...){...})`
// modules from WeChat compiled app-service.js bundles without executing any JS.
func splitAppServiceModules(src []byte) []splitModule {
	var out []splitModule
	seen := map[string]bool{}
	n := len(src)
	i := 0
	for i < n {
		idx := bytes.Index(src[i:], []byte("define("))
		if idx < 0 {
			break
		}
		pos := i + idx
		// Ensure `define(` is not part of a longer identifier like `redefine(`.
		if pos > 0 {
			prev := src[pos-1]
			if (prev >= 'a' && prev <= 'z') || (prev >= 'A' && prev <= 'Z') || (prev >= '0' && prev <= '9') || prev == '_' || prev == '$' || prev == '.' {
				i = pos + 7
				continue
			}
		}
		p := pos + 7
		for p < n && (src[p] == ' ' || src[p] == '\t' || src[p] == '\r' || src[p] == '\n') {
			p++
		}
		if p >= n || (src[p] != '"' && src[p] != '\'') {
			i = p
			continue
		}
		q := src[p]
		p++
		nameStart := p
		for p < n && src[p] != q && src[p] != '\n' {
			if src[p] == '\\' {
				p += 2
				continue
			}
			p++
		}
		if p >= n || src[p] != q {
			i = pos + 7
			continue
		}
		rawName := string(src[nameStart:p])
		p++
		// Advance to `, function(...) {`
		for p < n && (src[p] == ' ' || src[p] == '\t' || src[p] == '\r' || src[p] == '\n') {
			p++
		}
		if p >= n || src[p] != ',' {
			i = p
			continue
		}
		p++
		for p < n && (src[p] == ' ' || src[p] == '\t' || src[p] == '\r' || src[p] == '\n') {
			p++
		}
		if !bytes.HasPrefix(src[p:], []byte("function")) {
			i = p
			continue
		}
		p += 8
		// Skip parameter list `(...)` to opening `{`
		for p < n && src[p] != '{' && src[p] != ';' {
			p++
		}
		if p >= n || src[p] != '{' {
			i = p
			continue
		}
		bodyStart := p + 1
		endBrace := scanMatchingBrace(src, p)
		if endBrace < bodyStart {
			i = pos + 7
			continue
		}
		rel := strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(rawName), "\\", "/"), "/")
		if validRoute(rel) && strings.HasSuffix(strings.ToLower(rel), ".js") && !seen[rel] && endBrace-bodyStart > 0 && endBrace-bodyStart <= 2<<20 {
			body := bytes.TrimSpace(src[bodyStart:endBrace])
			if len(body) > 0 {
				seen[rel] = true
				out = append(out, splitModule{rel: rel, body: body})
			}
		}
		i = endBrace + 1
	}
	return out
}

func scanMatchingBrace(src []byte, openIdx int) int {
	depth := 0
	n := len(src)
	var quote byte
	inLineComment, inBlockComment, escaped := false, false, false
	for i := openIdx; i < n; i++ {
		c := src[i]
		if inLineComment {
			if c == '\n' {
				inLineComment = false
			}
			continue
		}
		if inBlockComment {
			if c == '/' && i > openIdx && src[i-1] == '*' {
				inBlockComment = false
			}
			continue
		}
		if quote != 0 {
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == quote {
				quote = 0
			}
			continue
		}
		if c == '/' && i+1 < n {
			if src[i+1] == '/' {
				inLineComment = true
				i++
				continue
			}
			if src[i+1] == '*' {
				inBlockComment = true
				i++
				continue
			}
		}
		if c == '\'' || c == '"' || c == '`' {
			quote = c
			continue
		}
		if c == '{' {
			depth++
		} else if c == '}' {
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// formatMinifiedCode performs pure-Go, zero-execution line breaking on minified
// JS/JSON files so static scanners report accurate line numbers and snippets.
func formatMinifiedCode(ext string, raw []byte) []byte {
	if ext == ".json" {
		var buf bytes.Buffer
		if err := json.Indent(&buf, raw, "", "  "); err == nil {
			return buf.Bytes()
		}
		return raw
	}
	if ext != ".js" || len(raw) < 256 {
		return raw
	}
	newlines := bytes.Count(raw, []byte{'\n'})
	if newlines > 0 && len(raw)/(newlines+1) < 240 {
		return raw
	}
	var out bytes.Buffer
	out.Grow(len(raw) + len(raw)/16)
	var quote byte
	inLineComment, inBlockComment, escaped := false, false, false
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if inLineComment {
			out.WriteByte(c)
			if c == '\n' {
				inLineComment = false
			}
			continue
		}
		if inBlockComment {
			out.WriteByte(c)
			if c == '/' && i > 0 && raw[i-1] == '*' {
				inBlockComment = false
			}
			continue
		}
		if quote != 0 {
			out.WriteByte(c)
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == quote {
				quote = 0
			}
			continue
		}
		if c == '/' && i+1 < len(raw) {
			if raw[i+1] == '/' {
				inLineComment = true
				out.WriteByte(c)
				continue
			}
			if raw[i+1] == '*' {
				inBlockComment = true
				out.WriteByte(c)
				continue
			}
		}
		if c == '\'' || c == '"' || c == '`' {
			quote = c
			out.WriteByte(c)
			continue
		}
		out.WriteByte(c)
		if (c == ';' || c == '{' || c == '}') && (i+1 >= len(raw) || raw[i+1] != '\n') {
			out.WriteByte('\n')
		}
	}
	return out.Bytes()
}

func mkdirAllRoot(root *os.Root, rel string) error {
	parts := strings.Split(rel, "/")
	cur := ""
	for _, p := range parts {
		if p == "" || p == "." {
			continue
		}
		if cur == "" {
			cur = p
		} else {
			cur += "/" + p
		}
		if err := root.Mkdir(cur, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
	}
	return nil
}

func detectAppIDFromPath(path string) string {
	return reRelatedAppID.FindString(path)
}
