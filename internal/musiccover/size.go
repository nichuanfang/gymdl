package musiccover

// Size is the embedded cover size written to audio files.
const Size = 500

// PreviewSize is requested directly from the NetEase CDN for Telegram link
// previews. QQ uses its nearest available CDN bucket.
const PreviewSize = 320

// QQPreviewSize is a CDN bucket that QQ serves directly. QQ does not provide
// 320x320 for every album artwork; 300x300 avoids the fallback to the 500x500
// source while remaining larger than Telegram's standard thumbnail.
const QQPreviewSize = 300

// LibraryPreviewSize is the square size requested from Navidrome for Telegram
// link previews. The server returns this size directly.
const LibraryPreviewSize = 300
