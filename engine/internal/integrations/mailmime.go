package integrations

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"net/textproto"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	xhtml "golang.org/x/net/html"
	"golang.org/x/net/html/atom"
	"golang.org/x/net/html/charset"
)

const (
	maxMIMEDepth = 12
	maxMIMEParts = 500
	maxPartBytes = 25 << 20
)

var wordDecoder = &mime.WordDecoder{CharsetReader: func(label string, input io.Reader) (io.Reader, error) {
	return charset.NewReaderLabel(label, input)
}}

// mailAttachment describes one non-body MIME part. ID is the part path, such as "2" or "1.3".
type mailAttachment struct {
	ID        string `json:"attachment_id"`
	Name      string `json:"name"`
	MIMEType  string `json:"mime_type"`
	SizeBytes int    `json:"size_bytes"`
	Inline    bool   `json:"inline"`
	ContentID string `json:"content_id,omitempty"`
}

type parsedMail struct {
	Headers     map[string]any
	Text        string
	HTML        string
	Attachments []mailAttachment
	// Unreadable lists parts that could not be decoded.
	Unreadable int
}

type partVisitor func(path string, header textproto.MIMEHeader, body []byte) (stop bool)

// parseMail extracts headers, the best text and HTML bodies, and attachment
// metadata from an RFC 822 message.
func parseMail(source string) (*parsedMail, error) {
	msg, err := mail.ReadMessage(bufio.NewReader(strings.NewReader(source)))
	if err != nil {
		return nil, err
	}
	out := &parsedMail{Headers: map[string]any{}}
	for key, name := range map[string]string{"Reply-To": "reply_to", "In-Reply-To": "in_reply_to", "References": "references", "List-Unsubscribe": "list_unsubscribe"} {
		if value := msg.Header.Get(key); value != "" {
			out.Headers[name] = decodeHeader(value)
		}
	}
	header := textproto.MIMEHeader(msg.Header)
	var texts, htmls []string
	var state walkState
	err = walkPart("", header, msg.Body, 0, &state, func(path string, h textproto.MIMEHeader, body []byte) bool {
		mediaType, params, _ := mime.ParseMediaType(h.Get("Content-Type"))
		if mediaType == "" {
			mediaType = "text/plain"
		}
		disposition, dparams, _ := mime.ParseMediaType(h.Get("Content-Disposition"))
		name := partName(params, dparams)
		isBody := disposition != "attachment" && name == "" && (mediaType == "text/plain" || mediaType == "text/html")
		if isBody {
			text, ok := decodeText(body, params["charset"])
			if !ok {
				out.Unreadable++
				return false
			}
			if mediaType == "text/html" {
				htmls = append(htmls, text)
			} else {
				texts = append(texts, text)
			}
			return false
		}
		if name == "" {
			name = "attachment"
			if exts, _ := mime.ExtensionsByType(mediaType); len(exts) > 0 {
				name += exts[0]
			}
		}
		out.Attachments = append(out.Attachments, mailAttachment{
			ID: path, Name: name, MIMEType: mediaType, SizeBytes: len(body),
			Inline: disposition == "inline", ContentID: strings.Trim(h.Get("Content-Id"), "<> "),
		})
		return false
	})
	if err != nil && len(texts) == 0 && len(htmls) == 0 {
		return nil, err
	}
	out.Unreadable += state.undecodable
	out.Text = strings.Join(texts, "\n\n")
	out.HTML = strings.Join(htmls, "\n")
	if out.Text == "" && out.HTML != "" {
		out.Text = htmlToText(out.HTML)
	}
	return out, nil
}

// mailPart returns the decoded bytes and metadata of one attachment by part path.
func mailPart(source, id string) (*mailAttachment, []byte, error) {
	msg, err := mail.ReadMessage(bufio.NewReader(strings.NewReader(source)))
	if err != nil {
		return nil, nil, err
	}
	var found *mailAttachment
	var data []byte
	var state walkState
	_ = walkPart("", textproto.MIMEHeader(msg.Header), msg.Body, 0, &state, func(path string, h textproto.MIMEHeader, body []byte) bool {
		if path != id {
			return false
		}
		mediaType, params, _ := mime.ParseMediaType(h.Get("Content-Type"))
		if mediaType == "" {
			mediaType = "text/plain"
		}
		disposition, dparams, _ := mime.ParseMediaType(h.Get("Content-Disposition"))
		name := partName(params, dparams)
		if name == "" {
			name = "attachment"
			if exts, _ := mime.ExtensionsByType(mediaType); len(exts) > 0 {
				name += exts[0]
			}
		}
		found = &mailAttachment{ID: path, Name: name, MIMEType: mediaType, SizeBytes: len(body), Inline: disposition == "inline"}
		data = body
		return true
	})
	if found == nil {
		return nil, nil, errors.New("attachment not found")
	}
	return found, data, nil
}

var errStop = errors.New("stop")

type walkState struct{ parts, undecodable int }

func walkPart(path string, header textproto.MIMEHeader, body io.Reader, depth int, state *walkState, visit partVisitor) error {
	state.parts++
	if state.parts > maxMIMEParts || depth > maxMIMEDepth {
		return errors.New("message structure is too complex")
	}
	mediaType, params, err := mime.ParseMediaType(header.Get("Content-Type"))
	if err == nil && strings.HasPrefix(mediaType, "multipart/") && params["boundary"] != "" {
		reader := multipart.NewReader(body, params["boundary"])
		for index := 1; ; index++ {
			part, err := reader.NextRawPart()
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return err
			}
			childPath := strconv.Itoa(index)
			if path != "" {
				childPath = path + "." + childPath
			}
			if err := walkPart(childPath, part.Header, part, depth+1, state, visit); err != nil {
				return err
			}
		}
	}
	if path == "" {
		path = "1"
	}
	decoded, err := decodeTransfer(header.Get("Content-Transfer-Encoding"), body)
	if err != nil {
		state.undecodable++
		return nil
	}
	if visit(path, header, decoded) {
		return errStop
	}
	return nil
}

func decodeTransfer(encoding string, body io.Reader) ([]byte, error) {
	var reader io.Reader
	switch strings.ToLower(strings.TrimSpace(encoding)) {
	case "base64":
		reader = base64.NewDecoder(base64.StdEncoding, &base64Cleaner{r: body})
	case "quoted-printable":
		reader = quotedprintable.NewReader(body)
	default:
		reader = body
	}
	data, err := io.ReadAll(io.LimitReader(reader, maxPartBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxPartBytes {
		return nil, fmt.Errorf("part exceeds %d bytes", maxPartBytes)
	}
	return data, nil
}

// base64Cleaner drops whitespace and other bytes outside the base64 alphabet.
type base64Cleaner struct{ r io.Reader }

func (c *base64Cleaner) Read(p []byte) (int, error) {
	for {
		n, err := c.r.Read(p)
		kept := 0
		for _, b := range p[:n] {
			if (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '+' || b == '/' || b == '=' {
				p[kept] = b
				kept++
			}
		}
		if kept > 0 || err != nil {
			return kept, err
		}
	}
}

func decodeText(body []byte, label string) (string, bool) {
	if label == "" || strings.EqualFold(label, "utf-8") || strings.EqualFold(label, "us-ascii") {
		if utf8.Valid(body) {
			return string(body), true
		}
		label = "windows-1252"
	}
	reader, err := charset.NewReaderLabel(label, bytes.NewReader(body))
	if err != nil {
		return "", false
	}
	data, err := io.ReadAll(reader)
	if err != nil {
		return "", false
	}
	return strings.ToValidUTF8(string(data), "\uFFFD"), true
}

func partName(params, dparams map[string]string) string {
	for _, value := range []string{dparams["filename"], params["name"]} {
		if value != "" {
			name := decodeHeader(value)
			name = strings.Map(func(r rune) rune {
				if r == '/' || r == '\\' || r < 0x20 {
					return '_'
				}
				return r
			}, name)
			if len(name) > 255 {
				name = name[:255]
			}
			return name
		}
	}
	return ""
}

func decodeHeader(value string) string {
	decoded, err := wordDecoder.DecodeHeader(value)
	if err != nil {
		return value
	}
	return decoded
}

var spaceRun = regexp.MustCompile(`[ \t\f\v\x{00a0}]+`)

// htmlToText renders HTML as readable plain text with block structure.
func htmlToText(input string) string {
	root, err := xhtml.Parse(strings.NewReader(input))
	if err != nil {
		return ""
	}
	var b strings.Builder
	var walk func(*xhtml.Node)
	walk = func(n *xhtml.Node) {
		if n.Type == xhtml.TextNode {
			b.WriteString(spaceRun.ReplaceAllString(strings.ReplaceAll(n.Data, "\n", " "), " "))
			return
		}
		if n.Type == xhtml.ElementNode {
			switch n.DataAtom {
			case atom.Script, atom.Style, atom.Head, atom.Title, atom.Template:
				return
			case atom.Br:
				b.WriteString("\n")
				return
			case atom.Img:
				if alt := attr(n, "alt"); alt != "" {
					b.WriteString("[" + alt + "]")
				}
				return
			case atom.Li:
				b.WriteString("\n- ")
			}
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
		if n.Type == xhtml.ElementNode {
			switch n.DataAtom {
			case atom.P, atom.Div, atom.Tr, atom.Table, atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6, atom.Blockquote, atom.Ul, atom.Ol, atom.Pre, atom.Hr:
				b.WriteString("\n")
			case atom.Td, atom.Th:
				b.WriteString("\t")
			case atom.A:
				if href := attr(n, "href"); strings.HasPrefix(href, "http") && !strings.Contains(textContent(n), href) {
					b.WriteString(" <" + href + ">")
				}
			}
		}
	}
	walk(root)
	lines := strings.Split(b.String(), "\n")
	for i, line := range lines {
		lines[i] = strings.TrimSpace(line)
	}
	return strings.TrimSpace(blankLines.ReplaceAllString(strings.Join(lines, "\n"), "\n\n"))
}
