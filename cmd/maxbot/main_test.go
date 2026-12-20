package main

import (
	"strings"
	"testing"
)

func TestAnnouncementMessage(t *testing.T) {
	msg := formatNotification("https://example.org/", "resident_announcement", notificationData{AnnouncementID: 17, Title: "<тест>", ResidentName: "Иван", Description: "Сдам место"})
	for _, part := range []string{"Новое объявление № 17", "&lt;тест&gt;", "Иван", "Сдам место", "https://example.org/resident-announcements"} {
		if !strings.Contains(msg, part) {
			t.Fatal(msg)
		}
	}
	if strings.Contains(msg, "Заявка №") {
		t.Fatal(msg)
	}
}
