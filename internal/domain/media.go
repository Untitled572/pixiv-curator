package domain

import (
	"net/url"
	"strings"
)

// ValidAvatarURL also accepts Pixiv's static default avatar. It does not expand
// the artwork/CDN target allowlist used by selection or preview forwarding.
func ValidAvatarURL(raw string) bool {
	if ValidImageURL(raw) {
		return true
	}
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && strings.EqualFold(u.Hostname(), "s.pximg.net") &&
		(u.Port() == "" || u.Port() == "443") && u.User == nil && u.Fragment == "" &&
		u.EscapedPath() == "/common/images/no_profile.png" && u.RawQuery == ""
}

// ValidImageURL is the format boundary for catalog data. Network address checks
// are additionally required when opening a connection or following a redirect.
func ValidImageURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && strings.EqualFold(u.Hostname(), "i.pximg.net") && (u.Port() == "" || u.Port() == "443") && u.User == nil && u.Fragment == "" && strings.HasPrefix(u.Path, "/")
}

// LargePreviewURL derives Pixiv's official 600x1200_90 large preview URL from a
// stored 540x540_70 medium preview URL, falling back to originalURL or previewURL.
func LargePreviewURL(previewURL, originalURL string) string {
	const mediumPrefix = "/c/540x540_70/img-master/"
	const largePrefix = "/c/600x1200_90/img-master/"
	if ValidImageURL(previewURL) && strings.Contains(previewURL, mediumPrefix) {
		derived := strings.Replace(previewURL, mediumPrefix, largePrefix, 1)
		if ValidImageURL(derived) {
			return derived
		}
	}
	if ValidImageURL(originalURL) {
		return originalURL
	}
	if ValidImageURL(previewURL) {
		return previewURL
	}
	return ""
}
