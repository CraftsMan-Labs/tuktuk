package main

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"time"

	"tuktuk/internal/connector"
	"tuktuk/internal/engine"
	"tuktuk/internal/plan"
)

func deliver(root *os.Root, source, path string) error {
	url, err := serverURL(root)
	if err != nil {
		return err
	}
	registry, err := connector.Load(root)
	if err != nil {
		return err
	}
	grant, ok := registry[source]
	if !ok {
		return errors.New("unknown connector source")
	}
	body, err := readFile(path, connector.MaxEnvelopeBytes)
	if err != nil {
		return err
	}
	event, err := connector.Decode(body)
	if err != nil {
		return err
	}
	if err := grant.Validate(event); err != nil {
		return err
	}

	req, err := http.NewRequest(http.MethodPost, url+"/hooks/"+source, bytes.NewReader(body))
	if err != nil {
		return err
	}
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-TukTuk-Timestamp", timestamp)
	req.Header.Set("X-TukTuk-Signature", grant.Sign(timestamp, body))
	resp, err := sendLocal(req, runAdvanceTimeout)
	if err != nil {
		return errors.New("cannot deliver event to TukTuk server")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("delivery failed (HTTP %d)", resp.StatusCode)
	}

	const maxAcknowledgement = 1024
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAcknowledgement+1))
	if err != nil {
		return errors.New("cannot read delivery acknowledgement")
	}
	want := "started"
	if event.ParentID != "" {
		want = "delivered"
	}
	var ack engine.Delivery
	if len(data) > maxAcknowledgement ||
		json.Unmarshal(data, &ack, json.RejectUnknownMembers(true)) != nil ||
		!plan.ValidID(ack.RunID) || (ack.Result != want && ack.Result != "duplicate") {
		return errors.New("invalid delivery acknowledgement")
	}
	data, err = json.Marshal(ack)
	if err != nil {
		return err
	}
	_, err = fmt.Println(string(data))
	return err
}
