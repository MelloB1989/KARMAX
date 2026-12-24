package safety

// More ways to give a password to a command, or to a request it makes.
func init() {
	commandRules = append(commandRules,
		secretRule{re: secretRe(`\bredis-cli\s(?:[^\n|;]*?\s)?-a\s+["']?([^\s"']+)`)},
		secretRule{re: secretRe(`\b(?:docker|podman|nerdctl|buildah|skopeo|helm|oras|crane)\s(?:[^\n|;]*?\s)?login\s(?:[^\n|;]*?\s)?-p(?:=|\s*)["']?([^\s"']+)`)},
		// htpasswd -nb name …, htpasswd -bc file name …
		secretRule{re: secretRe(`\bhtpasswd\s+` + htpasswdFlags + `(?:-[a-zA-Z]*(?:n[a-zA-Z]*b|b[a-zA-Z]*n)[a-zA-Z]*|-n\s+` + htpasswdFlags + `-b|-b\s+` + htpasswdFlags + `-n)\s+` + htpasswdFlags + `[^\s-]\S*\s+["']?([^\s"']+)`)},
		secretRule{re: secretRe(`\bhtpasswd\s+` + htpasswdFlags + `-[a-mo-zA-Z]*b[a-mo-zA-Z]*\s+` + htpasswdFlags + `[^\s-]\S*\s+[^\s-]\S*\s+["']?([^\s"']+)`)},
		// Authorization: Bearer …, however short.
		secretRule{re: secretRe(`(?i)\bauthorization["']?\s*[:=]\s*["']?(?:bearer|basic|token|digest|apikey|key)\s+["']?([^\s"'<>]+)`)},
		secretRule{re: secretRe(`(?i)\bauthorization["']?\s*[:=]\s*["']?([^\s"'<>]*\d[^\s"'<>]*)`)},
		// The address of a Teams or Outlook hook.
		secretRule{re: secretRe(`(?i)\b(?:[\w-]+\.webhook\.office\.com|outlook\.office(?:365)?\.com)/webhook(?:b2)?/([^\s"'<>|)]+)`)},
	)
}

// htpasswdFlags are options of htpasswd, some with a number after them.
const htpasswdFlags = `(?:-\S+\s+(?:\d+\s+)?)*?`
