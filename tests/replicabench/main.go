// Command replicabench is a loopback SQLite writer for the replica benchmark.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"path/filepath"
	"sync"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-core/database"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/replica"
)

// Detach the batch before asking Litestream to sync. A commit that races with
// the socket call must wait for the next round. Never hold the database writer.
type groups struct {
	mu      sync.Mutex
	pending []chan error
}

func (g *groups) wait() error {
	done := make(chan error, 1)
	g.mu.Lock()
	g.pending = append(g.pending, done)
	g.mu.Unlock()
	select {
	case err := <-done:
		return err
	case <-time.After(2 * time.Second):
		return fmt.Errorf("group wait timed out")
	}
}

func (g *groups) run(sock *replica.Socket) {
	// Schedule from the actual start so slow syncs cannot bunch subsequent rounds.
	for {
		time.Sleep(time.Until(g.round(sock).Add(time.Second)))
	}
}

func (g *groups) round(sock *replica.Socket) time.Time {
	g.mu.Lock()
	batch := g.pending
	g.pending = nil
	g.mu.Unlock()
	start := time.Now()
	if len(batch) > 0 {
		err := sock.Wait(context.Background())
		for _, done := range batch {
			done <- err
		}
	}
	return start
}

func main() {
	path := flag.String("db", "", "absolute live SQLite path")
	socket := flag.String("socket", "", "Litestream socket (empty for baseline)")
	flag.Parse()
	controller, err := database.NewController(filepath.Dir(*path))
	if err != nil {
		log.Fatal(err)
	}
	db, err := controller.Connect(*path)
	if err != nil {
		log.Fatal(err)
	}
	db.DB().SetMaxOpenConns(1)
	if _, err := db.NewQuery("CREATE TABLE writes(id TEXT PRIMARY KEY)").Execute(); err != nil {
		log.Fatal(err)
	}
	var group groups
	if *socket != "" {
		sock := replica.NewSocket(*socket, 2*time.Second, *path)
		if err := sock.BindPath(*path); err != nil {
			log.Fatal(err)
		}
		go group.run(sock)
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(listener.Addr())
	log.Fatal(http.Serve(listener, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Query().Get("id")
		if r.Method != "POST" || id == "" {
			http.Error(w, "expected POST with id", 400)
			return
		}
		if _, err := db.DB().Exec("INSERT INTO writes VALUES (?)", id); err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		if *socket != "" {
			if err := group.wait(); err != nil {
				w.Header().Set("X-Replica-Unconfirmed", "1")
			}
		}
		fmt.Fprint(w, id)
	})))
}
