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
		"photo.jpg":        "photo.jpg",
		"a/b/c.jpg":        "c.jpg",
		"/abs/path/f.png":  "f.png",
		"../../etc/passwd": "passwd",
		"..\\..\\evil.exe": "evil.exe", // backslash traversal (non-allowed ext, but base survives)
		"":                 "image.jpg",
		".":                "image.jpg",
		"..":               "image.jpg",
		"/":                "image.jpg",
		"dir/":             "dir", // filepath.Base strips the trailing slash
	}
	for in, want := range cases {
		if got := sanitizeFilename(in); got != want {
			t.Errorf("sanitizeFilename(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestValidateImageMagic(t *testing.T) {
	jpg := append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, make([]byte, 20)...)
	png := append([]byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}, make([]byte, 4)...)
	webp := []byte("RIFF\x00\x00\x00\x00WEBP")
	bmp := append([]byte{'B', 'M'}, make([]byte, 8)...)
	okCases := []struct {
		ext  string
		head []byte
	}{
		{".jpg", jpg}, {".jpeg", jpg}, {".png", png}, {".webp", webp}, {".bmp", bmp},
	}
	for _, c := range okCases {
		if !validateImageMagic(c.ext, c.head) {
			t.Errorf("validateImageMagic(%q) = false, want true", c.ext)
		}
	}
	badHead := []byte("this is definitely not an image")
	for _, ext := range []string{".jpg", ".jpeg", ".png", ".webp", ".bmp"} {
		if validateImageMagic(ext, badHead) {
			t.Errorf("validateImageMagic(%q, text bytes) = true, want false", ext)
		}
	}
	if validateImageMagic(".gif", []byte{0x47, 0x49, 0x46}) {
		t.Error("validateImageMagic(.gif) = true, want false")
	}
	if validateImageMagic(".jpg", nil) || validateImageMagic(".png", []byte{0x89}) {
		t.Error("short/empty heads must not match")
	}
}
