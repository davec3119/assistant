package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"os"

	"tailscale.com/tsnet"
)

// const port = ":8080"
const ollamaURL = "http://localhost:11434/api/generate"
const openAIURL = "http://ai/v1/chat/completions"
const ttsURL = "http://ai/v1/connectors/openaiTTS/v1/audio/speech"
const hermesURL = "http://127.0.0.1:8642/v1/chat/completions"

// Struct for incoming client request
type ClientRequest struct {
	Prompt string `json:"prompt"`
	Target string `json:"target"` //local or external
}

//type IncomingRequest struct {
//	Messages []Message `json:"messages"`
//	Target string `json:"target"` //local or external
//}

type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// Structs for Ollama
type OllamaRequest struct {
	Model  string `json:"model"`
	Prompt string `json:"prompt"`
	Stream bool   `json:"stream"`
}

type OllamaResponse struct {
	Response string `json:"response"`
}

// Structs for OpenAI
type OpenAIChatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}
type OpenAIRequest struct {
	Model    string              `json:"model"`
	Messages []OpenAIChatMessage `json:"messages"`
}

type OpenAIResponse struct {
	Choices []struct {
		Message OpenAIChatMessage `json:"message"`
	} `json:"choices"`
}

// Struct for OpenAI TTS Request
type OpenAITTSRequest struct {
	Model string `json:"model"`
	Input string `json:"input"`
	Voice string `json:"voice"`
}

func main() {
	// Get Tailscale authkey from env variables
	tsAuthKey := os.Getenv("TS_AUTHKEY")
	if tsAuthKey == "" {
		log.Fatal("Error: TS_AUTHKEY environment variable is not set")
	}

	// Initialize Tailscale node
	s := &tsnet.Server{
		Hostname: "assistant", //name of the application in Tailscale app
		AuthKey:  tsAuthKey,
		Dir:      "./tsnet-state", //save Tailscale keys here so it doesn't have to reregister a new IP every restart
	}
	defer s.Close()

	// Start a listener on the Tailscale network (port 80)
	log.Printf("Connecting to Tailscale as '%s'...", s.Hostname)
	ln, err := s.ListenTLS("tcp", ":443")
	if err != nil {
		log.Fatalf("Failed to listen on the Tailscale network: %v", err)
	}
	defer ln.Close()

	// Set up standard HTTP routes
	mux := http.NewServeMux()
	mux.Handle("/", http.FileServer(http.Dir("./public")))
	mux.HandleFunc("/api/chat", handleChat)
	mux.HandleFunc("/api/whoami", handleWhoAmI(s))

	log.Printf("Server is now running on Tailscale.")
	log.Printf("Access it from your Tailscale devices at: https://%s.tail88dd4f.ts.net", s.Hostname)

	// Serve HTTP traffic
	if err := http.Serve(ln, mux); err != nil {
		log.Fatalf("Server failed: %v", err)
	}
}

func handleChat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var clientReq ClientRequest
	if err := json.NewDecoder(r.Body).Decode(&clientReq); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	var aiText string
	var audioBase64 string

	if clientReq.Target == "external" {

		// External - OpenAI
		log.Println("DEBUG: routing to OpenAI")

		// Create request for external model
		openAIPayload := OpenAIRequest{
			Model: "gpt-5-mini",
			Messages: []OpenAIChatMessage{
				{Role: "system", Content: "You are a voice assistant. Do not use markdown or bulleted lists. Only use plain spoken text."},
				{Role: "user", Content: clientReq.Prompt},
			},
		}

		reqBody, _ := json.Marshal(openAIPayload)

		req, err := http.NewRequest("POST", openAIURL, bytes.NewBuffer(reqBody))
		if err != nil {
			log.Printf("ERROR: FAiled to create HTTP Request object: %v", err)
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer dummy-key-aperture") // Send a dummy key. The key will be replaced by Aperture.

		client := &http.Client{}
		log.Println("DEBUG: Sending request to OpenAI...")
		resp, err := client.Do(req)
		if err != nil || resp.StatusCode != 200 {
			buf := new(bytes.Buffer)
			buf.ReadFrom(resp.Body)
			log.Printf("ERROR: Network request to OpenAI failed: %s", buf.String())
			http.Error(w, "OpenAI API unreachable", http.StatusInternalServerError)
			return
		}
		defer resp.Body.Close()

		log.Printf("DEBUG: OpenAI responded with status code: %d", resp.StatusCode)
		if resp.StatusCode != 200 {
			buf := new(bytes.Buffer)
			buf.ReadFrom(resp.Body)
			log.Printf("ERROR: OpenAI rejected the request: %s", buf.String())
			http.Error(w, "OpenAI rejected request", http.StatusInternalServerError)
			return
		}

		// extract response text and generate audio
		var openAIResp OpenAIResponse
		json.NewDecoder(resp.Body).Decode(&openAIResp)
		if len(openAIResp.Choices) > 0 {
			aiText = openAIResp.Choices[0].Message.Content
		}
		if len(openAIResp.Choices) > 0 {
			aiText = openAIResp.Choices[0].Message.Content
			audioBase64 = generateTTSBase64(aiText) // generate the audio of the response text
			log.Printf("DEBUG: External - Successfully retrieved response: %s", aiText)
		}

	} else if clientReq.Target == "hermes" {

		// Hermes Agent
		hermesPayload := OpenAIRequest{
			Model: "hermes-agent",
			Messages: []OpenAIChatMessage{
				{Role: "user", Content: clientReq.Prompt},
			},
		}

		reqBody, _ := json.Marshal(hermesPayload)

		req, _ := http.NewRequest("POST", hermesURL, bytes.NewBuffer(reqBody))
		req.Header.Set("Content-Type", "application/json")

		// secret key
		hermesKey := os.Getenv("HERMES_AUTHKEY")
		if hermesKey == "" {
			log.Fatal("Error: HERMES_AUTHKEY environment variable is not set")
		}

		req.Header.Set("Authorization", "Bearer "+hermesKey)

		client := &http.Client{}
		resp, err := client.Do(req)
		if err != nil {
			http.Error(w, "Hermes Agent gateway unreachable.", http.StatusInternalServerError)
			return
		}
		defer resp.Body.Close()

		// extract response text and generate audio
		var hermesResp OpenAIResponse
		json.NewDecoder(resp.Body).Decode(&hermesResp)
		if len(hermesResp.Choices) > 0 {
			aiText = hermesResp.Choices[0].Message.Content
			audioBase64 = generateTTSBase64(aiText) // generate the audio of the response text
			log.Printf("DEBUG: Hermes - Successfully retrieved response: %s", aiText)
		}

	} else {
		// Internal - Ollama

		// prepare request for Ollama
		ollamaReq := OllamaRequest{
			Model:  "gemma4:12b",
			Prompt: "You are a voice assistant. Do not use markdown or bulleted lists. Only use plain spoken text. " + clientReq.Prompt,
			Stream: false, //non-streaming required for the browser to read the full sentence at once
		}
		reqBody, _ := json.Marshal(ollamaReq)

		//send to local Ollama
		resp, err := http.Post(ollamaURL, "application/json", bytes.NewBuffer(reqBody))
		if err != nil {
			http.Error(w, "Ollama unreachable", http.StatusInternalServerError)
			return
		}
		defer resp.Body.Close()

		var ollamaResp OllamaResponse
		json.NewDecoder(resp.Body).Decode(&ollamaResp)
		aiText = ollamaResp.Response
		log.Printf("DEBUG: Local - Successfully retrieved response: %s", aiText)

	}

	// return response to frontend
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{
		"response":     aiText,
		"audio_base64": audioBase64,
	})
}

// fetch the identity of the Tailscale user
func handleWhoAmI(srv *tsnet.Server) http.HandlerFunc {

	return func(w http.ResponseWriter, r *http.Request) {
		// Get Tailscale local client
		lc, err := srv.LocalClient()
		if err != nil {
			http.Error(w, "Failed to get Tailscale client", http.StatusInternalServerError)
			return
		}

		// query tailscale for user identity
		who, err := lc.WhoIs(r.Context(), r.RemoteAddr)
		if err != nil {
			// Developer accessed locally outside of the tailnet
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]string{
				"login_name": "Local Developer",
				"name":       "Developer",
			})
			return
		}

		// send Tailscale profile to the front end
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{
			"login_name": who.UserProfile.LoginName,
			"name":       who.UserProfile.DisplayName,
		})

	}

}

// Call the TTS API using Aperture
func generateTTSBase64(text string) string {

	// this function takes a text string and sends it to OpenAI's TTS API

	ttsPayload := OpenAITTSRequest{
		Model: "tts-1",
		Input: text,
		Voice: "alloy",
	}
	reqBody, _ := json.Marshal(ttsPayload)

	req, err := http.NewRequest("POST", ttsURL, bytes.NewBuffer(reqBody))
	if err != nil {
		log.Printf("ERROR: Failed to create TTS Request object: %v", err)
		return ""
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer dummy-token") // Use a dummy token - the real token is saved in Aperture

	client := &http.Client{}
	resp, err := client.Do(req)
	if err != nil || resp.StatusCode != 200 {
		bodyBytes, _ := io.ReadAll((resp.Body))
		log.Printf(ttsURL)
		log.Printf("ERROR: Aperture/TTS: Status Code: %d, Response: %s", resp.StatusCode, string(bodyBytes))
		log.Printf("TTS Error: %v", err)
		return ""
	}
	defer resp.Body.Close()

	// Read the mp3 and convert to a base64 string
	audioBytes, _ := io.ReadAll(resp.Body)
	return base64.StdEncoding.EncodeToString(audioBytes)
}
