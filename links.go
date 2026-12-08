package main

import (
	"net/url"
	"regexp"
	"strings"
)

var linkRe = regexp.MustCompile(`(?i)\b(?:https?://|www\.)[^\s<>"']+`)

// findLinks devuelve los enlaces http(s) de un texto, sin repetir y sin la puntuación final.
func findLinks(t string) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range linkRe.FindAllString(t, -1) {
		m = strings.TrimRight(m, ".,;:!?)]}\u00bb\u201d")
		if strings.HasPrefix(strings.ToLower(m), "www.") {
			m = "https://" + m
		}
		if u, err := url.Parse(m); err != nil || u.Host == "" || seen[m] {
			continue
		}
		seen[m] = true
		out = append(out, m)
	}
	return out
}

// linkHost da solo el dominio, para decirlo por voz al abrir.
func linkHost(u string) string {
	if p, err := url.Parse(u); err == nil && p.Host != "" {
		return strings.TrimPrefix(p.Host, "www.")
	}
	return "el enlace"
}
