// Package web contient l'interface web, intégrée au binaire.
package web

import "embed"

//go:embed index.html app.css app.js vendor
var Files embed.FS
