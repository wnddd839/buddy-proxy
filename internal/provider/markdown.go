package provider

import "strings"

// atxFixer 在行首把 `##标题` 修成 `## 标题`（CommonMark ATX 必须有空格）。
// GLM 等模型常省略该空格，客户端就把 ## 当纯文本；CLIProxyAPI 一类代理会补空格。
// 围栏代码块（``` / ~~~）内部原样透传，不做标题修补。
type atxFixer struct {
	lineStart bool
	hashes    int
	inFence   bool
	fenceChar rune
	fenceLen  int

	lineScanState      int // 0=leading spaces, 1=fence run, 2=after run, 3=not a fence line
	lineIndent         int
	lineChar           rune
	lineRun            int
	lineTrailWS        bool
	lineExtraFenceChar bool
}

func newATXFixer() *atxFixer {
	f := &atxFixer{lineStart: true}
	f.resetLineScan()
	return f
}

func (f *atxFixer) resetLineScan() {
	f.lineScanState = 0
	f.lineIndent = 0
	f.lineChar = 0
	f.lineRun = 0
	f.lineTrailWS = true
	f.lineExtraFenceChar = false
}

// scanFenceRune 跟踪当前行是否为围栏开启/关闭行。
// 只记录元数据，流式输出不等待整行；状态在换行时提交。
func (f *atxFixer) scanFenceRune(r rune) {
	switch f.lineScanState {
	case 0:
		switch {
		case r == ' ':
			f.lineIndent++
			if f.lineIndent > 3 {
				f.lineScanState = 3
			}
		case r == '`' || r == '~':
			f.lineChar = r
			f.lineRun = 1
			f.lineScanState = 1
		default:
			f.lineScanState = 3
		}
	case 1:
		if r == f.lineChar {
			f.lineRun++
			return
		}
		f.lineScanState = 2
		if r != ' ' && r != '\t' && r != '\r' {
			f.lineTrailWS = false
			if f.lineChar == '`' && r == '`' {
				f.lineExtraFenceChar = true
			}
		}
	case 2:
		if r != ' ' && r != '\t' && r != '\r' {
			f.lineTrailWS = false
			if f.lineChar == '`' && r == '`' {
				f.lineExtraFenceChar = true
			}
		}
	}
}

func (f *atxFixer) commitLine() {
	if f.lineScanState == 1 || f.lineScanState == 2 {
		if !f.inFence {
			if f.lineRun >= 3 && !(f.lineChar == '`' && f.lineExtraFenceChar) {
				f.inFence = true
				f.fenceChar = f.lineChar
				f.fenceLen = f.lineRun
			}
		} else if f.lineChar == f.fenceChar && f.lineRun >= f.fenceLen && f.lineTrailWS {
			f.inFence = false
			f.fenceChar = 0
			f.fenceLen = 0
		}
	}
}

func (f *atxFixer) Feed(s string) string {
	if f == nil || s == "" {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 4)
	for _, r := range s {
		if r == '\n' {
			f.commitLine()
			b.WriteRune(r)
			f.lineStart = true
			f.hashes = 0
			f.resetLineScan()
			continue
		}
		f.scanFenceRune(r)
		if !f.inFence {
			if f.hashes > 0 {
				switch {
				case r == '#' && f.hashes < 6:
					f.hashes++
				case r != ' ' && r != '\t' && r != '\n' && r != '\r' && r != '#':
					// 只修 ##–######；单个 # 留给 #include / shebang / #define。
					if f.hashes >= 2 {
						b.WriteByte(' ')
					}
					f.hashes = 0
					f.lineStart = false
				default:
					f.hashes = 0
					if r != '\n' && r != '\r' {
						f.lineStart = false
					}
				}
			} else if f.lineStart && r == '#' {
				f.hashes = 1
			} else if r != '\n' && r != '\r' {
				f.lineStart = false
			}
		}
		b.WriteRune(r)
	}
	return b.String()
}
