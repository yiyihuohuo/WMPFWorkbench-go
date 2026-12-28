// The pinned compiler uses the UTF-8 subset of the Web Encoding API.
// JavaScriptCore provides ECMAScript but does not install DOM globals.
var exports = {}
class TextEncoder {
  encode(text) {
    const bytes = unescape(encodeURIComponent(text))
    return Uint8Array.from(bytes, c => c.charCodeAt(0))
  }
}
class TextDecoder {
  decode(bytes = new Uint8Array()) {
    let raw = ''
    for (let i = 0; i < bytes.length; i += 8192) {
      raw += String.fromCharCode(...bytes.subarray(i, i + 8192))
    }
    return decodeURIComponent(escape(raw))
  }
}
