package main

import (
	"bytes"
	_ "embed"
	"fmt"
	"html/template"
	"os"
	"path/filepath"
	"strings"
)

const (
	help       = "使用帮助"
	daily      = "日常查询"
	actions    = "操作与纠错"
	reminders  = "消息提醒"
	typography = "排版测试"
)

type example struct {
	Name, Title, Section, Input string
	File, ReferenceFile         string
	Width, Height               int
	Text, Link                  string
}

type gallerySection struct {
	ID, Name string
	Items    []example
}

func writeGallery(dir string, examples []example) error {
	bySection := make(map[string][]example)
	for _, item := range examples {
		if item.File != "" {
			file := filepath.Join("reference", item.File)
			if _, err := os.Stat(filepath.Join(dir, file)); err == nil {
				item.ReferenceFile = filepath.ToSlash(file)
			}
		}
		bySection[item.Section] = append(bySection[item.Section], item)
	}
	var sections []gallerySection
	for _, name := range []string{help, daily, actions, reminders, typography} {
		if items := bySection[name]; len(items) != 0 {
			sections = append(sections, gallerySection{ID: fmt.Sprintf("section-%d", len(sections)+1), Name: name, Items: items})
		}
	}
	var output bytes.Buffer
	if err := galleryTemplate.Execute(&output, sections); err != nil {
		return fmt.Errorf("build example gallery: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.html"), output.Bytes(), 0o644); err != nil {
		return fmt.Errorf("write example gallery: %w", err)
	}
	return nil
}

//go:embed gallery.html
var galleryHTML string

var galleryTemplate = template.Must(template.New("gallery").Funcs(template.FuncMap{
	"lines": func(text string) []string { return strings.Split(text, "\n") },
}).Parse(galleryHTML))
