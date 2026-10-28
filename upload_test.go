package main

import "testing"

func TestIsAllowedImage(t *testing.T) {
	ok := []string{
		"a.jpg", "b.jpeg", "c.png", "d.webp", "e.bmp",
		"F.JPG", "g.Jpeg", "h.PnG", // case-insensitive
	}
	for _, n := range ok {
		if !isAllowedImage(n) {
			t.Errorf("isAllowedImage(%q) = false, want true", n)
		}
	}
	bad := []string{
		"x.gif", "y.txt", "z.exe", "noext", "a.zip", // zip handled separately
		"b.jpg.exe", "c.svg", "d.html", "e.pdf",
	}
	for _, n := range bad {
		if isAllowedImage(n) {
			t.Errorf("isAllowedImage(%q) = true, want false", n)
		}
	}
}

func TestSanitizeFilename(t *testing.T) {
	cases := map[string]string{
		"photo.jpg":            "photo.jpg",
		"a/b/c.jpg":            "c.jpg",
		"/abs/path/f.png":      "f.png",
		"../../etc/passwd":     "passwd",
		"..\\..\\evil.exe":     "evil.exe", // backslash traversal (non-allowed ext, but base survives)
		"":                     "image.jpg",
		".":                    "image.jpg",
		"..":                   "image.jpg",
		"/":                    "image.jpg",
		"dir/":                 "dir", // filepath.Base strips the trailing slash
	}
	for in, want := range cases {
		if got := sanitizeFilename(in); got != want {
			t.Errorf("sanitizeFilename(%q) = %q, want %q", in, got, want)
		}
	}
}
