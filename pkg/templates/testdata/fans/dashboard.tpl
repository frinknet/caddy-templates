{{ if not .User }}
  {{ redirect "/login" 303 }}
{{ end }}
{{ respond 200 (dict "X-Page" "dashboard") }}