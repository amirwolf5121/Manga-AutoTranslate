package main

import (
	_ "embed"
	"encoding/json"
	"net/http"
	"strings"
)


var catalogJSON []byte



type languageOption struct {
	Code string `json:"code"`
	Name string `json:"name"`
	Dir  string `json:"dir"`
}

var catalog struct {
	Options  []languageOption
	Messages map[string]json.RawMessage
}

func init() {
	if err := json.Unmarshal(catalogJSON, &catalog); err != nil {
		panic(err)
	}
}

func deviceLanguage(preferred []string) string {
	for _, tag := range preferred {
		tag = strings.ToLower(strings.ReplaceAll(tag, "_", "-"))
		if strings.HasPrefix(tag, "zh-hant") || tag == "zh-tw" || tag == "zh-hk" || tag == "zh-mo" {
			return "zh-Hant"
		}
		code, _, _ := strings.Cut(tag, "-")
		switch code {
		case "iw":
			code = "he"
		case "in":
			code = "id"
		case "nb", "nn":
			code = "no"
		}
		if catalog.Messages[code] != nil {
			return code
		}
	}
	return "en"
}

func (c *controller) language(w http.ResponseWriter, requested string, preferred []string) {
	code := requested
	readError := false
	if code == "" {
		data, err := c.profile(false, nil, nil)
		
		readError = err != nil
		code = data["mt.ui"]
		if catalog.Messages[code] == nil {
			code = deviceLanguage(preferred)
		}
	} else {
		if catalog.Messages[code] == nil {
			http.Error(w, "", 400)
			return
		}
		if _, err := c.profile(true, settings{"mt.ui": code}, nil); err != nil {
			http.Error(w, "", 500)
			return
		}
	}
	result := map[string]any{"code": code, "messages": catalog.Messages[code]}
	if requested == "" {
		result["readError"] = readError
		result["options"] = catalog.Options
		result["fallback"] = catalog.Messages["en"]
	}
	json.NewEncoder(w).Encode(result)
}
