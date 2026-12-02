// Package web 嵌入前端构建产物（web/dist）。
package web

import (
	"embed"
	"io/fs"
)

// all: 前缀保证以 _ 或 . 开头的文件也被嵌入。
//
//go:embed all:dist
var dist embed.FS

// FS 返回以 dist 为根的文件系统。
func FS() fs.FS {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err)
	}
	return sub
}
