// The seed command creates one demo login per role through the API, for people who want
// to try the system by hand. Running it again changes nothing.
//
//	go run ./cmd/seed -base http://localhost:8080
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/joho/godotenv"
)

// These logins are public, they're in the README. They have no special rights.
const password = "tomato-demo-2026"

type object = map[string]any

var demos = []struct {
	role, path string
	body       object
}{
	{"customer", "/api/auth/register", object{"email": "customer@demo.tomato.test", "name": "Demo Customer", "lat": 12.9784, "lng": 77.6408}},
	{"restaurant", "/api/admin/restaurants", object{"email": "restaurant@demo.tomato.test", "name": "Demo Kitchen", "lat": 12.9716, "lng": 77.6412,
		"menu": []object{{"name": "Paneer Roll", "price": 120}, {"name": "Veg Biryani", "price": 180}, {"name": "Mango Lassi", "price": 70}}}},
	{"rider", "/api/admin/riders", object{"email": "rider@demo.tomato.test", "name": "Demo Rider", "capacity": 2}},
}

func main() {
	_ = godotenv.Load()
	base := flag.String("base", "http://localhost:8080", "server")
	flag.Parse()
	if err := seed(strings.TrimRight(*base, "/")); err != nil {
		fmt.Fprintln(os.Stderr, "seed:", err)
		os.Exit(1)
	}
}

func seed(base string) error {
	code, admin, err := post(base+"/api/auth/login", "", object{"email": os.Getenv("ADMIN_EMAIL"), "password": os.Getenv("ADMIN_PASSWORD")})
	if err != nil || code != 200 {
		return fmt.Errorf("admin login failed (HTTP %d, %v); check ADMIN_EMAIL and ADMIN_PASSWORD", code, err)
	}
	for _, d := range demos {
		d.body["password"] = password
		code, _, err := post(base+d.path, admin.Token, d.body)
		if err != nil || (code != 201 && code != 409) { // 409: it exists already
			return fmt.Errorf("creating the %s failed (HTTP %d, %v)", d.role, code, err)
		}
		// Whoever created it, the login in the README has to work.
		code, me, err := post(base+"/api/auth/login", "", object{"email": d.body["email"], "password": password})
		if err != nil || code != 200 || me.Role != d.role {
			return fmt.Errorf("the %s can't log in (HTTP %d, %v)", d.role, code, err)
		}
		fmt.Printf("%-10s  %s  %s\n", d.role, d.body["email"], me.ID)
	}
	return nil
}

type session struct{ ID, Role, Token string }

func post(url, token string, body any) (int, session, error) {
	var out session
	raw, err := json.Marshal(body)
	if err != nil {
		return 0, out, err
	}
	req, err := http.NewRequest("POST", url, bytes.NewReader(raw))
	if err != nil {
		return 0, out, err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := (&http.Client{Timeout: 90 * time.Second}).Do(req) // a sleeping server needs time
	if err != nil {
		return 0, out, err
	}
	defer res.Body.Close()
	if res.StatusCode < 300 {
		err = json.NewDecoder(res.Body).Decode(&out)
	}
	return res.StatusCode, out, err
}
