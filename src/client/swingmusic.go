package client

import (
	"bytes"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"explo/src/config"
	"explo/src/models"
	"explo/src/util"
)

type SwingMusicAuthResponse struct {
	Accesstoken  string `json:"accesstoken"`
	Refreshtoken string `json:"refreshtoken"`
}

type SwingMusicSearchResponse struct {
	Results []SwingMusicTrack `json:"results"`
	More    bool              `json:"more"`
}

type SwingMusicTrack struct {
	TrackHash    string             `json:"trackhash"`
	Title        string             `json:"title"`
	Album        string             `json:"album"`
	Artists      []SwingMusicArtist `json:"artists"`
	AlbumArtists []SwingMusicArtist `json:"albumartists"`
	Duration     int                `json:"duration"`
	Filepath     string             `json:"filepath"`
	Folder       string             `json:"folder"`
}

type SwingMusicArtist struct {
	Name       string `json:"name"`
	ArtistHash string `json:"artisthash"`
}

type SwingMusicPlaylist struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

type SwingMusicPlaylistsResponse struct {
	Data []SwingMusicPlaylist `json:"data"`
}

type SwingMusicCreatePlaylistResponse struct {
	Playlist SwingMusicPlaylist `json:"playlist"`
}

type SwingMusic struct {
	HttpClient *util.HttpClient
	Cfg        config.ClientConfig
	Token      string
}

func NewSwingMusic(cfg config.ClientConfig, httpClient *util.HttpClient) *SwingMusic {
	return &SwingMusic{
		Cfg:        cfg,
		HttpClient: httpClient,
	}
}

func (c *SwingMusic) GetAuth() error {
	loginPayload := fmt.Sprintf(`{"username": "%s", "password": "%s"}`, c.Cfg.Creds.User, c.Cfg.Creds.Password)

	body, err := c.HttpClient.MakeRequest("POST", c.Cfg.URL+"/auth/login", bytes.NewReader([]byte(loginPayload)), nil)
	if err != nil {
		return fmt.Errorf("swingmusic login failed: %s", err.Error())
	}

	var authResp SwingMusicAuthResponse
	if err := util.ParseResp(body, &authResp); err != nil {
		return fmt.Errorf("swingmusic login parse failed: %s", err.Error())
	}

	if authResp.Accesstoken == "" {
		return fmt.Errorf("swingmusic login returned empty token")
	}

	c.Token = authResp.Accesstoken
	slog.Info("swingmusic: authenticated successfully")
	return nil
}

func (c *SwingMusic) AddHeader() error {
	c.Cfg.Creds.Headers = map[string]string{
		"Authorization": "Bearer " + c.Token,
	}
	return nil
}

func (c *SwingMusic) GetLibrary() error {
	return nil
}

func (c *SwingMusic) AddLibrary() error {
	return nil
}

func (c *SwingMusic) SearchSongs(tracks []*models.Track) error {
	for _, track := range tracks {
		searchQuery := fmt.Sprintf("%s %s", util.CleanSearchTitle(track.CleanTitle), track.MainArtist)
		searchURL := fmt.Sprintf("%s/search/?q=%s&itemtype=tracks&limit=20", c.Cfg.URL, url.QueryEscape(searchQuery))

		body, err := c.HttpClient.MakeRequest("GET", searchURL, nil, c.Cfg.Creds.Headers)
		if err != nil {
			slog.Debug("[swingmusic] search request failed", "query", searchQuery, "err", err.Error())
			continue
		}

		var searchResp SwingMusicSearchResponse
		if err := util.ParseResp(body, &searchResp); err != nil {
			slog.Debug("[swingmusic] search parse failed", "query", searchQuery, "err", err.Error())
			continue
		}

		if len(searchResp.Results) == 0 {
			if track.MusicBrainzTrackID != "" {
				slog.Debug("[swingmusic] using fallback MB TrackID search", "mbid", track.MusicBrainzTrackID)
				searchURL = fmt.Sprintf("%s/search/?q=%s&itemtype=tracks&limit=20", c.Cfg.URL, url.QueryEscape(track.MusicBrainzTrackID))
				body, err = c.HttpClient.MakeRequest("GET", searchURL, nil, c.Cfg.Creds.Headers)
				if err != nil {
					slog.Debug("[swingmusic] MBID search failed", "err", err.Error())
					continue
				}
				if err := util.ParseResp(body, &searchResp); err != nil {
					slog.Debug("[swingmusic] MBID search parse failed", "err", err.Error())
					continue
				}
			}

			if len(searchResp.Results) == 0 {
				slog.Debug(fmt.Sprintf("[swingmusic] no results found for %s", searchQuery))
				continue
			}
		}

		normalizedCleanTitle := util.NormalizeTitle(track.CleanTitle)
		for _, result := range searchResp.Results {
			normalizedResultTitle := util.NormalizeTitle(result.Title)
			resultArtist := ""
			if len(result.Artists) > 0 {
				resultArtist = result.Artists[0].Name
			}

			titleMatch := normalizedResultTitle == normalizedCleanTitle
			artistMatch := util.ContainsFold(resultArtist, track.MainArtist)
			albumMatch := util.ContainsFold(result.Album, track.Album)
			pathMatch := util.ContainsFold(result.Filepath, track.File)
			durationMatch := util.Abs(result.Duration-(track.Duration/1000)) < 10

			if titleMatch && (albumMatch || artistMatch) {
				track.ID = result.TrackHash
				track.Present = true
				break
			}

			if track.File != "" && durationMatch && pathMatch {
				track.ID = result.TrackHash
				track.Present = true
				break
			}
		}

		if !track.Present {
			slog.Debug(fmt.Sprintf("[swingmusic] no matching tracks for %s", searchQuery))
		}
	}
	return nil
}

func (c *SwingMusic) RefreshLibrary() error {
	scanURL := c.Cfg.URL + "/notsettings/trigger-scan"
	payload := bytes.NewReader([]byte(`{"full_scan": false}`))
	if _, err := c.HttpClient.MakeRequest("POST", scanURL, payload, c.Cfg.Creds.Headers); err != nil {
		return fmt.Errorf("swingmusic scan trigger failed: %s", err.Error())
	}
	slog.Info("swingmusic: library scan triggered")
	return nil
}

func (c *SwingMusic) CheckRefreshState() bool {
	return false
}

func (c *SwingMusic) CreatePlaylist(tracks []*models.Track) error {
	createPayload := fmt.Sprintf(`{"name": "%s"}`, c.Cfg.PlaylistName)
	createURL := c.Cfg.URL + "/playlists/new"

	body, err := c.HttpClient.MakeRequest("POST", createURL, bytes.NewReader([]byte(createPayload)), c.Cfg.Creds.Headers)
	if err != nil {
		// 409 = playlist already exists, try to find it
		slog.Debug("swingmusic: create playlist returned error, searching for existing", "err", err.Error())
		if searchErr := c.SearchPlaylist(); searchErr != nil {
			return fmt.Errorf("swingmusic create/search playlist failed: %s", searchErr.Error())
		}
		if c.Cfg.PlaylistID == "" {
			return fmt.Errorf("swingmusic create playlist failed and could not find existing: %s", err.Error())
		}
	} else {
		var createResp SwingMusicCreatePlaylistResponse
		if err := util.ParseResp(body, &createResp); err != nil {
			return fmt.Errorf("swingmusic create playlist parse failed: %s", err.Error())
		}
		c.Cfg.PlaylistID = fmt.Sprintf("%d", createResp.Playlist.ID)
	}

	if c.Cfg.PlaylistID == "" {
		return fmt.Errorf("swingmusic: no playlist ID after create/search")
	}

	var trackHashes []string
	for _, track := range tracks {
		if track.Present {
			trackHashes = append(trackHashes, track.ID)
		}
	}

	if len(trackHashes) == 0 {
		return nil
	}

	addPayload := fmt.Sprintf(`{"itemtype": "tracks", "itemhash": "%s"}`, strings.Join(trackHashes, ","))
	addURL := fmt.Sprintf("%s/playlists/%s/add", c.Cfg.URL, c.Cfg.PlaylistID)

	if _, err := c.HttpClient.MakeRequest("POST", addURL, bytes.NewReader([]byte(addPayload)), c.Cfg.Creds.Headers); err != nil {
		return fmt.Errorf("swingmusic add tracks to playlist failed: %s", err.Error())
	}

	return nil
}

func (c *SwingMusic) SearchPlaylist() error {
	listURL := c.Cfg.URL + "/playlists"
	body, err := c.HttpClient.MakeRequest("GET", listURL, nil, c.Cfg.Creds.Headers)
	if err != nil {
		return fmt.Errorf("swingmusic list playlists failed: %s", err.Error())
	}

	var resp SwingMusicPlaylistsResponse
	if err := util.ParseResp(body, &resp); err != nil {
		return fmt.Errorf("swingmusic list playlists parse failed: %s", err.Error())
	}

	for _, playlist := range resp.Data {
		if playlist.Name == c.Cfg.PlaylistName {
			c.Cfg.PlaylistID = fmt.Sprintf("%d", playlist.ID)
			return nil
		}
	}
	return nil
}

func (c *SwingMusic) UpdatePlaylist() error {
	if c.Cfg.PlaylistID == "" {
		slog.Debug("swingmusic: no playlist ID set, skipping update")
		return nil
	}

	var buf bytes.Buffer
	boundary := "----ExploSwingMusicBoundary"
	buf.WriteString("--" + boundary + "\r\n")
	buf.WriteString("Content-Disposition: form-data; name=\"name\"\r\n\r\n")
	buf.WriteString(c.Cfg.PlaylistName + "\r\n")
	buf.WriteString("--" + boundary + "\r\n")
	buf.WriteString("Content-Disposition: form-data; name=\"settings\"\r\n\r\n")
	buf.WriteString(`{"has_gif": false, "banner_pos": 50, "square_img": false, "pinned": false}` + "\r\n")
	buf.WriteString("--" + boundary + "\r\n")
	buf.WriteString("Content-Disposition: form-data; name=\"image\"; filename=\"\"\r\n")
	buf.WriteString("Content-Type: application/octet-stream\r\n\r\n")
	buf.WriteString("\r\n")
	buf.WriteString("--" + boundary + "--\r\n")

	updateURL := fmt.Sprintf("%s/playlists/%s/update", c.Cfg.URL, c.Cfg.PlaylistID)

	req, err := http.NewRequest("PUT", updateURL, &buf)
	if err != nil {
		return fmt.Errorf("swingmusic update playlist request failed: %s", err.Error())
	}

	for k, v := range c.Cfg.Creds.Headers {
		req.Header.Set(k, v)
	}
	req.Header.Set("Content-Type", "multipart/form-data; boundary="+boundary)

	resp, err := c.HttpClient.Client.Do(req)
	if err != nil {
		return fmt.Errorf("swingmusic update playlist failed: %s", err.Error())
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("swingmusic update playlist: status %d", resp.StatusCode)
	}

	return nil
}

func (c *SwingMusic) DeletePlaylist() error {
	if c.Cfg.PlaylistID == "" {
		slog.Debug("swingmusic: no playlist to delete")
		return nil
	}
	deleteURL := fmt.Sprintf("%s/playlists/%s/delete", c.Cfg.URL, c.Cfg.PlaylistID)
	if _, err := c.HttpClient.MakeRequest("DELETE", deleteURL, nil, c.Cfg.Creds.Headers); err != nil {
		return fmt.Errorf("swingmusic delete playlist failed: %s", err.Error())
	}
	return nil
}

func (c *SwingMusic) SetPlaylistArtwork(localPath string) error {
	if c.Cfg.PlaylistID == "" {
		return fmt.Errorf("swingmusic: no PlaylistID set")
	}
	return uploadPlaylistArtwork(c.HttpClient, c.Cfg.URL+"/playlists/"+c.Cfg.PlaylistID+"/update", localPath, c.Cfg.Creds.Headers)
}
