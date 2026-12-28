package source

import (
	"regexp"
	"sync"
)

// Build the two sets independently. Opening a preview or listing local
// projects needs neither; requesting API statistics alone needs no page map.
// APIPatterns holds read-only expressions shared by desktop and CLI.
type APIPatterns struct {
	URLs, CloudCall, WeakCloud, WxRequest, RelatedAppID, CloudEnv *regexp.Regexp
}

var apiPatterns = sync.OnceValue(func() APIPatterns {
	return APIPatterns{
		URLs:         regexp.MustCompile(`https?://[a-zA-Z0-9\-._~:/?#\[\]@!$&'*+,;=%]{6,200}`),
		CloudCall:    regexp.MustCompile(`(?s)callFunction\s*\(\s*\{[^{}]{0,200}?name\s*:\s*["']([^"'\\]{1,80})["']`),
		WeakCloud:    regexp.MustCompile(`(?s)["']name["']\s*:\s*["']([a-zA-Z][\w\-]{2,60})["'][^{}]{0,80}(?:data|success)`),
		WxRequest:    regexp.MustCompile(`(?s)wx\.(request|uploadFile|downloadFile|connectSocket)\s*\(\s*\{[^{}]{0,300}?url\s*:\s*["']([^'"]{4,200})["']`),
		RelatedAppID: regexp.MustCompile(`\bwx[0-9a-f]{16}\b`),
		CloudEnv:     regexp.MustCompile(`environment\s*:\s*["']([^"']{3,60})["']`),
	}
})

// SharedAPIPatterns returns the same compiled programs on every call.
// Callers must not change the matching mode of a shared regexp.
func SharedAPIPatterns() APIPatterns { return apiPatterns() }

// PagePatterns holds read-only expressions shared by desktop and CLI.
type PagePatterns struct {
	WXMLBind, WXMLOpenType, JSURLPath, JSCloudName *regexp.Regexp
}

var pagePatterns = sync.OnceValue(func() PagePatterns {
	return PagePatterns{
		WXMLBind:     regexp.MustCompile(`\b(?:bind|catch):?(?:tap|submit|input|change|confirm)=["']([A-Za-z0-9_$]+)["']`),
		WXMLOpenType: regexp.MustCompile(`\bopen-type=["']([A-Za-z0-9_-]+)["']`),
		JSURLPath:    regexp.MustCompile(`["'](https?://[^"'\\\s]{6,160}|/[a-zA-Z0-9_.-]+/[a-zA-Z0-9_./-]{2,120})["']`),
		JSCloudName:  regexp.MustCompile(`callFunction\s*\(\s*\{[^}]{0,120}?name\s*:\s*["']([^"']+)["']`),
	}
})

// SharedPagePatterns returns the same compiled programs on every call.
// Callers must not change the matching mode of a shared regexp.
func SharedPagePatterns() PagePatterns { return pagePatterns() }
