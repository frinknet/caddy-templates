<nav>
	{{ range .items }}
	<a href="{{ .url }}">{{ .label }}</a>
	{{ end }}
</nav>