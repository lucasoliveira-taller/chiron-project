package core

import (
	"errors"
	"fmt"
	"time"
)

// AlertmanagerMessage is the Alertmanager webhook payload, version 4.
type AlertmanagerMessage struct {
	Version           string              `json:"version"`
	GroupKey          string              `json:"groupKey"`
	TruncatedAlerts   int                 `json:"truncatedAlerts"`
	Status            Status              `json:"status"`
	Receiver          string              `json:"receiver"`
	GroupLabels       map[string]string   `json:"groupLabels"`
	CommonLabels      map[string]string   `json:"commonLabels"`
	CommonAnnotations map[string]string   `json:"commonAnnotations"`
	ExternalURL       string              `json:"externalURL"`
	Alerts            []AlertmanagerAlert `json:"alerts"`
}

// AlertmanagerAlert is one alert of an AlertmanagerMessage.
type AlertmanagerAlert struct {
	Status       Status            `json:"status"`
	Labels       map[string]string `json:"labels"`
	Annotations  map[string]string `json:"annotations"`
	StartsAt     time.Time         `json:"startsAt"`
	EndsAt       time.Time         `json:"endsAt"`
	GeneratorURL string            `json:"generatorURL"`
	Fingerprint  string            `json:"fingerprint"`
}

// Validate reports whether the message can be turned into an incident update.
func (m AlertmanagerMessage) Validate() error {
	if m.Version != "4" {
		return fmt.Errorf("unsupported version %q, want \"4\"", m.Version)
	}
	if m.GroupKey == "" {
		return errors.New("groupKey is empty")
	}
	if m.Status != StatusFiring && m.Status != StatusResolved {
		return fmt.Errorf("invalid status %q", m.Status)
	}
	if len(m.Alerts) == 0 {
		return errors.New("no alerts")
	}
	return nil
}

func (m AlertmanagerMessage) alerts() []Alert {
	out := make([]Alert, len(m.Alerts))
	for i, a := range m.Alerts {
		out[i] = Alert{
			Status:       a.Status,
			Labels:       a.Labels,
			Annotations:  a.Annotations,
			StartsAt:     a.StartsAt,
			EndsAt:       a.EndsAt,
			GeneratorURL: a.GeneratorURL,
			Fingerprint:  a.Fingerprint,
		}
		if a.Status != StatusResolved {
			// Alertmanager sends 0001-01-01 or a future expiry for firing alerts.
			out[i].EndsAt = time.Time{}
		}
	}
	return out
}
