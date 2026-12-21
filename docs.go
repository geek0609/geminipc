package main

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	maxDocArchiveBytes = 20 << 20
	maxDocEntries      = 500
	maxDocEntryBytes   = 10 << 20
	maxDocTotalBytes   = 20 << 20
)

var (
	errDocLimit = errors.New("office document exceeds safe extraction size limits")
	slideRe     = regexp.MustCompile(`^ppt/slides/slide(\d+)\.xml$`)
	sheetRe     = regexp.MustCompile(`^xl/worksheets/sheet(\d+)\.xml$`)
)

func isOfficeDoc(filePath string) (string, bool) {
	ext := strings.ToLower(path.Ext(strings.ReplaceAll(filePath, `\`, "/")))
	switch ext {
	case ".docx", ".xlsx", ".pptx":
		return ext, true
	default:
		return "", false
	}
}

func docCorruptErr(ext string) error {
	return fmt.Errorf("could not extract text from %s (file may be password-protected or corrupted); use download_link instead", ext)
}

func readZipXML(f *zip.File, xmlCount *int, total *int64) ([]byte, error) {
	*xmlCount++
	if *xmlCount > maxDocEntries {
		return nil, fmt.Errorf("%w (more than %d XML entries)", errDocLimit, maxDocEntries)
	}
	if f.UncompressedSize64 > maxDocEntryBytes {
		return nil, fmt.Errorf("%w (entry %s exceeds %d MB)", errDocLimit, f.Name, maxDocEntryBytes>>20)
	}
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, maxDocEntryBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxDocEntryBytes {
		return nil, fmt.Errorf("%w (entry %s exceeds %d MB)", errDocLimit, f.Name, maxDocEntryBytes>>20)
	}
	*total += int64(len(data))
	if *total > maxDocTotalBytes {
		return nil, fmt.Errorf("%w (total decompressed size exceeds %d MB)", errDocLimit, maxDocTotalBytes>>20)
	}
	return data, nil
}

func extractOfficeText(filePath, ext string) (string, error) {
	info, err := os.Stat(filePath)
	if err != nil {
		return "", err
	}
	if info.Size() > maxDocArchiveBytes {
		return "", fmt.Errorf("this %s file is over %d MB; use download_link instead", ext, maxDocArchiveBytes>>20)
	}
	zr, err := zip.OpenReader(filePath)
	if err != nil {
		return "", docCorruptErr(ext)
	}
	defer zr.Close()

	entries := make(map[string]*zip.File, len(zr.File))
	for _, f := range zr.File {
		entries[path.Clean(strings.TrimPrefix(strings.ReplaceAll(f.Name, `\`, "/"), "/"))] = f
	}
	var xmlCount int
	var total int64

	var text string
	switch ext {
	case ".docx":
		text, err = extractDOCX(entries, &xmlCount, &total)
	case ".xlsx":
		text, err = extractXLSX(entries, &xmlCount, &total)
	case ".pptx":
		text, err = extractPPTX(entries, &xmlCount, &total)
	default:
		return "", docCorruptErr(ext)
	}
	if err != nil {
		if errors.Is(err, errDocLimit) {
			return "", err
		}
		return "", docCorruptErr(ext)
	}
	return text, nil
}

func extractParagraphText(data []byte, paraTag, textTag, breakTag, tabTag string) (string, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	var out strings.Builder
	var para strings.Builder
	inPara := false
	inText := false
	flush := func() {
		if para.Len() > 0 || inPara {
			out.WriteString(para.String())
			out.WriteByte('\n')
			para.Reset()
		}
	}
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case paraTag:
				inPara = true
			case textTag:
				inText = true
			case breakTag:
				if inPara {
					para.WriteByte('\n')
				}
			case tabTag:
				if inPara {
					para.WriteByte('\t')
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case textTag:
				inText = false
			case paraTag:
				flush()
				inPara = false
			}
		case xml.CharData:
			if inText {
				para.Write(t)
			}
		}
	}
	return strings.TrimRight(out.String(), "\n"), nil
}

func extractDOCX(entries map[string]*zip.File, xmlCount *int, total *int64) (string, error) {
	doc := entries["word/document.xml"]
	if doc == nil {
		return "", errors.New("missing word/document.xml")
	}
	data, err := readZipXML(doc, xmlCount, total)
	if err != nil {
		return "", err
	}
	return extractParagraphText(data, "p", "t", "br", "tab")
}

func extractPPTX(entries map[string]*zip.File, xmlCount *int, total *int64) (string, error) {
	type slideEntry struct {
		num  int
		file *zip.File
	}
	var slides []slideEntry
	for name, f := range entries {
		m := slideRe.FindStringSubmatch(name)
		if m == nil {
			continue
		}
		num, err := strconv.Atoi(m[1])
		if err != nil {
			continue
		}
		slides = append(slides, slideEntry{num: num, file: f})
	}
	if len(slides) == 0 {
		return "", errors.New("no slides found")
	}
	slices.SortFunc(slides, func(a, b slideEntry) int { return a.num - b.num })
	var out strings.Builder
	for i, s := range slides {
		data, err := readZipXML(s.file, xmlCount, total)
		if err != nil {
			return "", err
		}
		txt, err := extractParagraphText(data, "p", "t", "br", "tab")
		if err != nil {
			return "", err
		}
		if i > 0 {
			out.WriteByte('\n')
		}
		fmt.Fprintf(&out, "=== Slide %d ===\n", s.num)
		if txt != "" {
			out.WriteString(txt)
			out.WriteByte('\n')
		}
	}
	return strings.TrimRight(out.String(), "\n"), nil
}

type sheetRef struct {
	name string
	path string
}

func extractXLSX(entries map[string]*zip.File, xmlCount *int, total *int64) (string, error) {
	var shared []string
	if ss := entries["xl/sharedStrings.xml"]; ss != nil {
		data, err := readZipXML(ss, xmlCount, total)
		if err != nil {
			return "", err
		}
		if shared, err = parseSharedStrings(data); err != nil {
			return "", err
		}
	}

	var sheets []sheetRef

	rels := map[string]string{}
	if rf := entries["xl/_rels/workbook.xml.rels"]; rf != nil {
		if data, err := readZipXML(rf, xmlCount, total); err == nil {
			rels = parseWorkbookRels(data)
		}
	}
	if wf := entries["xl/workbook.xml"]; wf != nil {
		if data, err := readZipXML(wf, xmlCount, total); err == nil {
			sheets = parseWorkbookSheets(data, rels, entries)
		}
	}
	if len(sheets) == 0 {
		type numSheet struct {
			num  int
			name string
		}
		var fallback []numSheet
		for name := range entries {
			if m := sheetRe.FindStringSubmatch(name); m != nil {
				if num, err := strconv.Atoi(m[1]); err == nil {
					fallback = append(fallback, numSheet{num: num, name: name})
				}
			}
		}
		slices.SortFunc(fallback, func(a, b numSheet) int { return a.num - b.num })
		for _, fb := range fallback {
			sheets = append(sheets, sheetRef{name: fmt.Sprintf("Sheet%d", fb.num), path: fb.name})
		}
	}
	if len(sheets) == 0 {
		return "", errors.New("no worksheets found")
	}

	var out strings.Builder
	for i, sh := range sheets {
		f := entries[sh.path]
		if f == nil {
			continue
		}
		data, err := readZipXML(f, xmlCount, total)
		if err != nil {
			return "", err
		}
		rows, err := parseWorksheet(data, shared)
		if err != nil {
			return "", err
		}
		if i > 0 {
			out.WriteByte('\n')
		}
		fmt.Fprintf(&out, "=== Sheet: %s ===\n", sh.name)
		for _, row := range rows {
			out.WriteString(strings.Join(row, "\t"))
			out.WriteByte('\n')
		}
	}
	return strings.TrimRight(out.String(), "\n"), nil
}

func parseSharedStrings(data []byte) ([]string, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	var out []string
	var cur strings.Builder
	inSI, inT := false, false
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "si":
				inSI = true
				cur.Reset()
			case "t":
				if inSI {
					inT = true
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inT = false
			case "si":
				out = append(out, cur.String())
				inSI = false
			}
		case xml.CharData:
			if inT {
				cur.Write(t)
			}
		}
	}
	return out, nil
}

func parseWorkbookRels(data []byte) map[string]string {
	dec := xml.NewDecoder(bytes.NewReader(data))
	out := map[string]string{}
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != "Relationship" {
			continue
		}
		var id, target string
		for _, attr := range se.Attr {
			switch attr.Name.Local {
			case "Id":
				id = attr.Value
			case "Target":
				target = attr.Value
			}
		}
		if id != "" && target != "" {
			clean := path.Clean(strings.TrimPrefix(strings.ReplaceAll(target, `\`, "/"), "/"))
			if !strings.HasPrefix(clean, "xl/") {
				clean = path.Clean("xl/" + clean)
			}
			out[id] = clean
		}
	}
	return out
}

func parseWorkbookSheets(data []byte, rels map[string]string, entries map[string]*zip.File) []sheetRef {
	dec := xml.NewDecoder(bytes.NewReader(data))
	var out []sheetRef
	idx := 0
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != "sheet" {
			continue
		}
		idx++
		var name, rid string
		for _, attr := range se.Attr {
			switch attr.Name.Local {
			case "name":
				name = attr.Value
			case "id":
				rid = attr.Value
			}
		}
		target := rels[rid]
		if target == "" || entries[target] == nil {
			target = fmt.Sprintf("xl/worksheets/sheet%d.xml", idx)
		}
		if entries[target] != nil {
			if name == "" {
				name = fmt.Sprintf("Sheet%d", idx)
			}
			out = append(out, sheetRef{name: name, path: target})
		}
	}
	return out
}

func parseWorksheet(data []byte, shared []string) ([][]string, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	var rows [][]string
	var curRow []string
	var cellType string
	var cellVal strings.Builder
	inRow, inCell, inV, inInline, inT := false, false, false, false, false
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "row":
				inRow = true
				curRow = nil
			case "c":
				if inRow {
					inCell = true
					cellType = ""
					cellVal.Reset()
					for _, attr := range t.Attr {
						if attr.Name.Local == "t" {
							cellType = attr.Value
						}
					}
				}
			case "v":
				if inCell {
					inV = true
				}
			case "is":
				if inCell {
					inInline = true
				}
			case "t":
				if inInline {
					inT = true
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "v":
				inV = false
			case "t":
				inT = false
			case "is":
				inInline = false
			case "c":
				if inCell {
					val := cellVal.String()
					if cellType == "s" {
						if idx, err := strconv.Atoi(strings.TrimSpace(val)); err == nil && idx >= 0 && idx < len(shared) {
							val = shared[idx]
						}
					}
					curRow = append(curRow, val)
					inCell = false
				}
			case "row":
				if inRow {
					rows = append(rows, curRow)
					inRow = false
				}
			}
		case xml.CharData:
			if inV || inT {
				cellVal.Write(t)
			}
		}
	}
	return rows, nil
}
