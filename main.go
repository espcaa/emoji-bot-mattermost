package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	"github.com/joho/godotenv"
	"golang.org/x/image/draw"
)

type WebSocketEvent struct {
	Event string          `json:"event"`
	Data  json.RawMessage `json:"data"`
}

type PostData struct {
	Post string `json:"post"`
}

type Post struct {
	ChannelID string         `json:"channel_id"`
	UserID    string         `json:"user_id"`
	Message   string         `json:"message"`
	RootID    string         `json:"root_id"`
	ID        string         `json:"id"`
	FileIDs   []string       `json:"file_ids"`
	Props     map[string]any `json:"props"`
}

type EmojiBotConfig struct {
	MattermostServerUrl string
	UserEmail           string
	UserPassword        string
	ChannelID           string
	AuthToken           string
	UserID              string
}

func initConfig() *EmojiBotConfig {
	cfg := &EmojiBotConfig{
		MattermostServerUrl: os.Getenv("WORKSPACE_URL"),
		UserEmail:           os.Getenv("EMAIL"),
		UserPassword:        os.Getenv("PASSWORD"),
		ChannelID:           os.Getenv("CHANNEL_ID"),
	}
	if cfg.MattermostServerUrl == "" || cfg.UserEmail == "" || cfg.UserPassword == "" || cfg.ChannelID == "" {
		log.Fatal("Environment variables WORKSPACE_URL, EMAIL, PASSWORD, and CHANNEL_ID must be set")
	}
	return cfg
}

func main() {
	err := godotenv.Load()
	if err != nil {
		log.Fatal("Error loading .env file")
	}
	cfg := initConfig()
	runBot(cfg)
}

func runBot(cfg *EmojiBotConfig) {
	log.Println("Starting Emoji Bot...")
	for {
		authToken, userId, err := login(cfg)
		if err != nil {
			log.Println("Login failed:", err)
			time.Sleep(5 * time.Second)
			continue
		}
		cfg.AuthToken = authToken
		cfg.UserID = userId

		err = listenWebSocket(cfg)
		if err != nil {
			log.Println("WebSocket error:", err)
			time.Sleep(5 * time.Second)
			continue
		}
	}
}

type LoginResponse struct {
	Id string `json:"id"`
}

func login(cfg *EmojiBotConfig) (string, string, error) {
	loginBody := map[string]string{
		"login_id": cfg.UserEmail,
		"password": cfg.UserPassword,
	}
	loginBodyJson, _ := json.Marshal(loginBody)
	resp, err := http.Post("https://"+cfg.MattermostServerUrl+"/api/v4/users/login", "application/json",
		bytes.NewBuffer(loginBodyJson))
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("status: %s", resp.Status)
	}

	authToken := resp.Header.Get("Token")
	if authToken == "" {
		return "", "", fmt.Errorf("no token returned")
	}

	var loginResp LoginResponse
	if err := json.NewDecoder(resp.Body).Decode(&loginResp); err != nil {
		return "", "", fmt.Errorf("failed to decode login response: %v", err)
	}

	log.Println("Login successful, token is:", authToken, "userID is:", loginResp.Id)
	return authToken, loginResp.Id, nil
}

func listenWebSocket(cfg *EmojiBotConfig) error {
	wsURL := "wss://" + cfg.MattermostServerUrl + "/api/v4/websocket"
	log.Println("Connecting to WebSocket at", wsURL)
	header := http.Header{}
	header.Set("Authorization", "Bearer "+cfg.AuthToken)

	c, _, err := websocket.DefaultDialer.Dial(wsURL, header)
	if err != nil {
		return err
	}
	defer c.Close()

	log.Println("Connected to WebSocket")

	for {
		_, message, err := c.ReadMessage()
		if err != nil {
			return err
		}

		var event WebSocketEvent
		if err := json.Unmarshal(message, &event); err != nil {
			continue
		}

		if event.Event == "posted" {
			var data PostData
			if err := json.Unmarshal(event.Data, &data); err != nil {
				continue
			}
			var post Post
			if err := json.Unmarshal([]byte(data.Post), &post); err != nil {
				continue
			}
			if post.ChannelID == cfg.ChannelID {
				log.Printf("New message from %s: %s\n", post.UserID, post.Message)
				if post.UserID != cfg.UserID {
					if len(post.FileIDs) > 0 {
						log.Println("This post has attachments:", post.FileIDs)
						for _, fileID := range post.FileIDs {
							fileURL := fmt.Sprintf("https://%s/api/v4/files/%s", cfg.MattermostServerUrl, fileID)
							log.Println("Processing file:", fileURL)
							data, err := downloadFile(cfg, fileID)
							if err != nil {
								log.Println("Failed to download file:", err)
								reply(cfg, post.Message, post.ID, "failed to download file: "+err.Error())
								continue
							}
							name := strings.Split(post.Message, " ")[0]
							filename := fileID
							err = createEmoji(cfg, name, data, filename)
							if err != nil {
								log.Println("Failed to create emoji:", err)
								reply(cfg, post.Message, post.ID, "failed to create emoji: "+err.Error())
							} else {
								log.Println("Emoji created with name:", name)
								reply(cfg, post.Message, post.ID, "emoji created with name: "+name)
							}
						}
					} else {
						reply(cfg, post.Message, post.ID, "no attachments detected...")
					}
				}
			}
		}
	}
}

func reply(cfg *EmojiBotConfig, msg string, rootID string, message string) {
	postBody := map[string]string{
		"channel_id": cfg.ChannelID,
		"message":    message,
	}
	if rootID != "" {
		postBody["root_id"] = rootID
	}
	postJSON, _ := json.Marshal(postBody)
	req, _ := http.NewRequest("POST", "https://"+cfg.MattermostServerUrl+"/api/v4/posts",
		bytes.NewBuffer(postJSON))
	req.Header.Set("Authorization", "Bearer "+cfg.AuthToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		log.Println("Failed to send reply:", err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		log.Println("Failed to send reply, status:", resp.Status)
	}
}

func downloadFile(cfg *EmojiBotConfig, fileID string) ([]byte, error) {
	url := fmt.Sprintf("https://%s/api/v4/files/%s", cfg.MattermostServerUrl, fileID)
	req, _ := http.NewRequest("GET", url, nil)
	req.Header.Set("Authorization", "Bearer "+cfg.AuthToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(resp.Body)
}

func createEmoji(cfg *EmojiBotConfig, name string, imgData []byte, filename string) error {
	var buf bytes.Buffer

	contentType := http.DetectContentType(imgData)

	if strings.HasSuffix(strings.ToLower(filename), ".gif") || contentType == "image/gif" {
		buf.Write(imgData)
	} else {
		img, _, err := image.Decode(bytes.NewReader(imgData))
		if err != nil {
			return err
		}
		resized := image.NewRGBA(image.Rect(0, 0, 128, 128))
		draw.CatmullRom.Scale(resized, resized.Bounds(), img, img.Bounds(), draw.Over, nil)
		if err := png.Encode(&buf, resized); err != nil {
			return err
		}
	}

	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)
	fw, _ := writer.CreateFormFile("image", filename)
	_, err := fw.Write(buf.Bytes())
	if err != nil {
		return err
	}

	emojiJSON := map[string]string{
		"name":       name,
		"creator_id": cfg.UserID,
	}
	emojiBytes, _ := json.Marshal(emojiJSON)
	_ = writer.WriteField("emoji", string(emojiBytes))
	writer.Close()

	req, _ := http.NewRequest("POST", "https://"+cfg.MattermostServerUrl+"/api/v4/emoji", body)
	req.Header.Set("Authorization", "Bearer "+cfg.AuthToken)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("failed to create emoji, status: %s, body: %s", resp.Status, string(data))
	}
	return nil
}
