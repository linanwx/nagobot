package channel

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/bwmarrin/discordgo"
)

type discordAPI map[string]string // URL path suffix → JSON body

func (a discordAPI) RoundTrip(req *http.Request) (*http.Response, error) {
	status, body := http.StatusNotFound, `{"message":"not found"}`
	for suffix, b := range a {
		if strings.HasSuffix(req.URL.Path, suffix) {
			status, body = http.StatusOK, b
		}
	}
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}, nil
}

func TestDiscordReactionAdd(t *testing.T) {
	api := discordAPI{
		"/channels/c1":              `{"id":"c1","type":0}`,
		"/channels/c1/messages/own": `{"id":"own","content":"Dinner at eight?","author":{"id":"bot1","username":"mybot","bot":true}}`,
		"/channels/c1/messages/bob": `{"id":"bob","content":"hi","author":{"id":"u2","username":"bob"}}`,
		"/users/u1":                 `{"id":"u1","username":"alice"}`,
	}
	alice := &discordgo.Member{User: &discordgo.User{ID: "u1", Username: "alice", GlobalName: "Alice"}}
	otherBot := &discordgo.Member{User: &discordgo.User{ID: "bot2", Bot: true}}

	cases := []struct {
		name         string
		guild        string
		user         string
		member       *discordgo.Member
		message      string
		emoji        discordgo.Emoji
		guilds       map[string]bool
		users        map[string]bool
		wantText     string // empty = the event must be dropped
		wantChatType string
		wantName     string
	}{
		{name: "guild", guild: "g1", user: "u1", member: alice, message: "own", emoji: discordgo.Emoji{Name: "👍"},
			wantText: "[reacted with 👍]", wantChatType: "group", wantName: "Alice"},
		{name: "dm", user: "u1", message: "own", emoji: discordgo.Emoji{Name: "👍"},
			wantText: "[reacted with 👍]", wantChatType: "dm", wantName: "alice"},
		{name: "custom emoji", guild: "g1", user: "u1", member: alice, message: "own", emoji: discordgo.Emoji{ID: "e1", Name: "party"},
			wantText: "[reacted with :party:]", wantChatType: "group", wantName: "Alice"},
		{name: "allowlisted", guild: "g1", user: "u1", member: alice, message: "own", emoji: discordgo.Emoji{Name: "👍"},
			guilds: map[string]bool{"g1": true}, users: map[string]bool{"u1": true},
			wantText: "[reacted with 👍]", wantChatType: "group", wantName: "Alice"},
		{name: "our own reaction", user: "bot1", message: "own", emoji: discordgo.Emoji{Name: "👀"}},
		{name: "another bot", guild: "g1", user: "bot2", member: otherBot, message: "own", emoji: discordgo.Emoji{Name: "👍"}},
		{name: "someone else's message", guild: "g1", user: "u1", member: alice, message: "bob", emoji: discordgo.Emoji{Name: "👍"}},
		{name: "unfetchable message", guild: "g1", user: "u1", member: alice, message: "gone", emoji: discordgo.Emoji{Name: "👍"}},
		{name: "guild not allowed", guild: "g1", user: "u1", member: alice, message: "own", emoji: discordgo.Emoji{Name: "👍"},
			guilds: map[string]bool{"g2": true}},
		{name: "user not allowed", user: "u1", message: "own", emoji: discordgo.Emoji{Name: "👍"},
			users: map[string]bool{"u2": true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dg, err := discordgo.New("Bot x")
			if err != nil {
				t.Fatalf("discordgo.New: %v", err)
			}
			dg.Client = &http.Client{Transport: api}
			dg.State.User = &discordgo.User{ID: "bot1", Bot: true}
			d := &DiscordChannel{
				allowedGuilds: tc.guilds,
				allowedUsers:  tc.users,
				messages:      make(chan *Message, 1),
				done:          make(chan struct{}),
			}
			d.setSession(dg)
			d.reactionHandler()(dg, &discordgo.MessageReactionAdd{
				MessageReaction: &discordgo.MessageReaction{
					UserID: tc.user, MessageID: tc.message, ChannelID: "c1", GuildID: tc.guild, Emoji: tc.emoji,
				},
				Member: tc.member,
			})

			var msg *Message
			select {
			case msg = <-d.messages:
			default:
			}
			if tc.wantText == "" {
				if msg != nil {
					t.Fatalf("event should have been dropped, got %+v", msg)
				}
				return
			}
			if msg == nil {
				t.Fatal("reaction was not delivered")
			}
			if msg.Text != tc.wantText || msg.Username != tc.wantName || msg.UserID != "u1" || msg.ChannelID != "discord:c1" {
				t.Errorf("unexpected message: %+v", msg)
			}
			if got := msg.Metadata["chat_type"]; got != tc.wantChatType {
				t.Errorf("chat_type = %q, want %q", got, tc.wantChatType)
			}
			if got := msg.Metadata["reply_context"]; got != "[Reply to mybot]: Dinner at eight?" {
				t.Errorf("reply_context = %q", got)
			}
			// A set ID would put the turn's lifecycle emoji on our own message.
			if msg.ID != "" {
				t.Errorf("ID = %q, want empty", msg.ID)
			}
		})
	}
}

func TestDiscordSessionSubscribesToReactions(t *testing.T) {
	dg, err := (&DiscordChannel{token: "x"}).newSession()
	if err != nil {
		t.Fatal(err)
	}
	want := discordgo.IntentsGuildMessageReactions | discordgo.IntentsDirectMessageReactions
	if dg.Identify.Intents&want != want {
		t.Errorf("intents %b lack the reaction intents", dg.Identify.Intents)
	}
}
