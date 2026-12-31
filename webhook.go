package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type endpoint struct {
	URL, Secret string
	Enabled     bool
}

func (d endpoint) validURL() bool {
	u, err := url.Parse(d.URL)
	return err == nil && u.Hostname() != "" && (u.Scheme == "http" || u.Scheme == "https")
}

func channelKey(prefix, address string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(prefix+address)))
}

func (c Config) channels() map[string]endpoint {
	ch := map[string]endpoint{"local": {}}
	for _, d := range c.Webhooks {
		if d.Enabled {
			ch[channelKey("false", d.URL)] = d
		}
	}
	return ch
}

func (c Config) deliveryChannels() map[string]endpoint {
	ch := c.channels()
	// 仅投递时兼容旧企业微信队列的键，避免新事件重复入队。
	for _, d := range c.Webhooks {
		if d.Enabled {
			ch[channelKey("true", d.URL)] = d
		}
	}
	return ch
}

func signature(key, data string) string {
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(data))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func (d endpoint) request(ctx context.Context, content string, all bool, now time.Time) (*http.Request, error) {
	u, err := url.Parse(d.URL)
	if err != nil {
		return nil, fmt.Errorf("推送地址错误")
	}
	var payload map[string]any
	var genericSigned bool
	switch strings.ToLower(u.Hostname()) {
	case "open.feishu.cn", "open.larksuite.com":
		if all {
			content += "\n<at user_id=\"all\">所有人</at>"
		}
		payload = map[string]any{"msg_type": "text", "content": map[string]string{"text": content}}
		if d.Secret != "" {
			ts := strconv.FormatInt(now.Unix(), 10)
			payload["timestamp"], payload["sign"] = ts, signature(ts+"\n"+d.Secret, "")
		}
	case "oapi.dingtalk.com":
		payload = map[string]any{"msgtype": "text", "text": map[string]string{"content": content}, "at": map[string]bool{"isAtAll": all}}
		if d.Secret != "" {
			ts := strconv.FormatInt(now.UnixMilli(), 10)
			q := u.Query()
			q.Set("timestamp", ts)
			q.Set("sign", signature(d.Secret, ts+"\n"+d.Secret))
			u.RawQuery = q.Encode()
		}
	default:
		// 同一份文本同时提供原通用接收端和群机器人使用的字段。
		msg := map[string]any{"content": content, "isMentioned": all}
		text := map[string]any{"content": content}
		if all {
			msg["mentionType"] = 1
			text["mentioned_list"] = []string{"@all"}
		}
		payload = map[string]any{"type": "text", "textMsg": msg, "msgtype": "text", "text": text}
		genericSigned = d.Secret != ""
	}
	body := encode(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewBufferString(body))
	if err != nil {
		return nil, fmt.Errorf("推送地址错误")
	}
	req.Header.Set("Content-Type", "application/json")
	if genericSigned {
		ts := strconv.FormatInt(now.Unix(), 10)
		req.Header.Set("X-Webhook-Timestamp", ts)
		req.Header.Set("X-Webhook-Signature", signature(d.Secret, ts+"."+body))
	}
	return req, nil
}

var client = &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func post(ctx context.Context, d endpoint, title, body string, all bool) error {
	req, err := d.request(ctx, title+"\n"+body, all, time.Now())
	if err != nil {
		return err
	}
	res, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("Webhook 连接失败")
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		return fmt.Errorf("HTTP %d", res.StatusCode)
	}
	return checkWebhookReply(strings.ToLower(req.URL.Hostname()), res.Body)
}

func checkWebhookReply(host string, body io.Reader) error {
	var ack struct {
		ErrCode, Code, StatusCode *int
	}
	err := json.NewDecoder(io.LimitReader(body, 8192)).Decode(&ack)
	code := ack.ErrCode
	switch host {
	case "open.feishu.cn", "open.larksuite.com":
		code = ack.Code
		if code == nil {
			code = ack.StatusCode
		}
	case "oapi.dingtalk.com":
		// 钉钉须明确返回 errcode=0。
	default:
		if err != nil || code == nil {
			return nil // 通用 HTTP 接收端可以只返回 2xx。
		}
	}
	if err != nil || code == nil {
		return fmt.Errorf("Webhook 未确认成功")
	}
	if *code != 0 {
		return fmt.Errorf("Webhook 返回错误码 %d", *code)
	}
	return nil
}
