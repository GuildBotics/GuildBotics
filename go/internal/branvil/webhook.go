package branvil

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"guildbotics/go/internal/base"
)

type webhookView struct {
	Set     bool    `json:"set"`
	Host    *string `json:"host"`
	Problem *string `json:"problem"`
}

type webhookInput struct {
	URL string `json:"url"`
}

func (a *App) webhookStatus(c *caller) (webhookView, error) {
	if err := c.requireOwner(); err != nil {
		return webhookView{}, err
	}
	if a.secrets.Vault == nil {
		problem := "The webhook vault is unavailable."
		return webhookView{Problem: &problem}, nil
	}
	value, found, err := a.secrets.Vault.Get(a.secrets.Webhook())
	if err != nil {
		problem := base.T("en", "integrations.branvil.api.webhook_read", "reason", err.Error())
		return webhookView{Problem: &problem}, nil
	}
	a.webhookMu.Lock()
	problem := a.webhookProblem
	a.webhookMu.Unlock()
	v := webhookView{Set: found, Problem: problem}
	if found {
		u, err := url.Parse(value)
		if err == nil {
			host := u.Hostname()
			v.Host = &host
		}
	}
	return v, nil
}

func (a *App) updateWebhook(c *caller, input *webhookInput) (webhookView, error) {
	if err := c.requireOwner(); err != nil {
		return webhookView{}, err
	}
	if a.secrets.Vault == nil {
		return webhookView{}, errUnavailable("The webhook vault is unavailable.")
	}
	name := a.secrets.Webhook()
	var err error
	if input == nil {
		err = a.secrets.Vault.Delete(name)
	} else {
		value := strings.TrimSpace(input.URL)
		u, parseErr := url.Parse(value)
		if parseErr != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
			return webhookView{}, errInvalid("The webhook URL must be an http or https URL.")
		}
		err = a.secrets.Vault.Set(name, u.String())
	}
	if err != nil {
		return webhookView{}, errUnavailable("%s", base.T("en", "integrations.branvil.api.webhook_write", "reason", err.Error()))
	}
	a.setWebhookProblem(nil)
	a.Events.Publish("upstream", "", "")
	return a.webhookStatus(c)
}

func (a *App) setWebhookProblem(err error) {
	a.webhookMu.Lock()
	defer a.webhookMu.Unlock()
	a.webhookProblem = nil
	if err != nil {
		message := err.Error()
		a.webhookProblem = &message
	}
}

// sendWebhook delivers a message, if a webhook is set, and records the last
// delivery problem.
func (a *App) sendWebhook(ctx context.Context, message string) error {
	_, err := deliverConfiguredWebhook(ctx, a.secrets, a.webhookClient, message)
	a.setWebhookProblem(err)
	return err
}

func deliverConfiguredWebhook(ctx context.Context, secrets Secrets, client *http.Client, message string) (bool, error) {
	if secrets.Vault == nil {
		return false, nil
	}
	to, set, err := secrets.Vault.Get(secrets.Webhook())
	if err != nil {
		return false, errors.New(base.T("en", "integrations.branvil.api.webhook_read", "reason", err.Error()))
	}
	if !set {
		return false, nil
	}
	err = deliverWebhook(ctx, client, strings.TrimSpace(to), message)
	return err == nil, err
}

func webhookClient(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func deliverWebhook(ctx context.Context, client *http.Client, to, message string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, to, bytes.NewReader(mustJSON(map[string]string{"text": message})))
	if err != nil {
		return errors.New("the webhook request failed")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "branvil/"+base.BuildVersion())
	resp, err := client.Do(req)
	if err != nil {
		var network *net.OpError
		var timeout net.Error
		switch {
		case errors.As(err, &timeout) && timeout.Timeout():
			return errors.New("the webhook request timed out")
		case errors.As(err, &network) && network.Op == "dial":
			return errors.New("could not connect to the webhook")
		default:
			return errors.New("the webhook request failed")
		}
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("the webhook answered %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
	}
	return nil
}
