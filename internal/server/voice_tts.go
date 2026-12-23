package server

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Local Kyutai PocketTTS server (pocket-ai-tts.service on 127.0.0.1:8295 by default).
// Lets Pocket AI Web and Pocket Hub (sandboxed WKWebView where browser speechSynthesis
// has no audio output) stream natural neural speech just like the iOS app.
const defaultPocketTTSURL = "http://127.0.0.1:8295"

var (
	ttsVoices       = []string{"alba", "marius", "javert", "jean", "fantine", "cosette", "eponine", "azelma"}
	ttsDefaultVoice = "alba"
	ttsHealthHTTP   = &http.Client{Timeout: 1500 * time.Millisecond}
	ttsSpeakHTTP    = &http.Client{Timeout: 90 * time.Second}
)

func pocketTTSBaseURL() string {
	v := strings.TrimSpace(os.Getenv("POCKET_TTS_URL"))
	if v == "" {
		return defaultPocketTTSURL
	}
	low := strings.ToLower(v)
	if low == "off" || low == "none" || low == "disabled" {
		return ""
	}
	return strings.TrimRight(v, "/")
}

func ttsHealthy(ctx context.Context, base string) bool {
	if base == "" {
		return false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/health", nil)
	if err != nil {
		return false
	}
	resp, err := ttsHealthHTTP.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return resp.StatusCode == http.StatusOK
}

// fixStreamingWavHeader rewrites pocket-tts streaming placeholder sizes (2 GB)
// to the exact byte lengths so Safari / WKWebView (CoreAudio) decodes the WAV cleanly.
func fixStreamingWavHeader(wav []byte) []byte {
	if len(wav) < 44 || string(wav[0:4]) != "RIFF" || string(wav[8:12]) != "WAVE" {
		return wav
	}
	binary.LittleEndian.PutUint32(wav[4:8], uint32(len(wav)-8))
	// Walk chunks starting at offset 12 to find the "data" chunk.
	for off := 12; off+8 <= len(wav); {
		chunkID := string(wav[off : off+4])
		if chunkID == "data" {
			binary.LittleEndian.PutUint32(wav[off+4:off+8], uint32(len(wav)-(off+8)))
			break
		}
		chunkSize := int(binary.LittleEndian.Uint32(wav[off+4 : off+8]))
		next := off + 8 + chunkSize
		if chunkSize%2 == 1 {
			next++
		}
		if next <= off || next > len(wav) {
			break
		}
		off = next
	}
	return wav
}

// GET /api/v1/tts: whether server-side PocketTTS is running and which voices are available.
func (s *Server) handleTTSStatus(w http.ResponseWriter, r *http.Request) {
	base := pocketTTSBaseURL()
	ok := ttsHealthy(r.Context(), base)
	writeJSON(w, http.StatusOK, map[string]any{
		"available":     ok,
		"engine":        "pocket-tts",
		"voices":        ttsVoices,
		"default_voice": ttsDefaultVoice,
	})
}

// POST /api/v1/tts: synthesize plain speech via local PocketTTS and return a valid audio/wav.
func (s *Server) handleTTSSpeak(w http.ResponseWriter, r *http.Request) {
	base := pocketTTSBaseURL()
	if base == "" {
		writeErr(w, http.StatusServiceUnavailable, "Server neural TTS is disabled.")
		return
	}

	var in struct {
		Text  string `json:"text"`
		Voice string `json:"voice"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "send {text, voice} as JSON")
		return
	}
	text := strings.TrimSpace(in.Text)
	if text == "" {
		writeErr(w, http.StatusBadRequest, "text is required")
		return
	}
	if len(text) > 4000 {
		text = text[:4000]
	}

	voice := strings.ToLower(strings.TrimSpace(in.Voice))
	if voice == "" {
		voice = ttsDefaultVoice
	} else if !slices.Contains(ttsVoices, voice) {
		writeErr(w, http.StatusBadRequest, "unknown voice")
		return
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("text", text)
	_ = mw.WriteField("voice_url", voice)
	_ = mw.Close()

	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, base+"/tts", &body)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "tts request failed")
		return
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())

	resp, err := ttsSpeakHTTP.Do(req)
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		s.log.Warn("pocket-tts request", "err", err)
		writeErr(w, http.StatusBadGateway, "PocketTTS server is unreachable.")
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		s.log.Warn("pocket-tts error", "status", resp.StatusCode, "body", strings.TrimSpace(string(msg)))
		writeErr(w, http.StatusBadGateway, "PocketTTS synthesis failed.")
		return
	}

	wav, err := io.ReadAll(io.LimitReader(resp.Body, 32*1024*1024))
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		writeErr(w, http.StatusBadGateway, "PocketTTS stream interrupted.")
		return
	}
	wav = fixStreamingWavHeader(wav)

	w.Header().Set("Content-Type", "audio/wav")
	w.Header().Set("Content-Length", strconv.Itoa(len(wav)))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(wav)
}
