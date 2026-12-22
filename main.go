// Server 2 of the Ignus 2027 app: passes at the gate, scanning, Wi-Fi logins, mess codes and content.
package main

import (
	"fmt"
	"log"
	"os"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// openDB is PocketBase's own setup with two changes: a smaller cache, because the VM has 1 GB of
// memory, and synchronous=FULL, so an entry can't be lost if the VM loses power right after it.
func openDB(path string) (*dbx.DB, error) {
	return dbx.Open("sqlite", path+"?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=journal_size_limit(200000000)&_pragma=synchronous(FULL)&_pragma=foreign_keys(ON)&_pragma=temp_store(MEMORY)&_pragma=cache_size(-8000)&_defensive=1")
}

func main() {
	if err := loadDotEnv(".env"); err != nil {
		log.Fatal("cannot read .env: ", err)
	}
	pb := pocketbase.NewWithConfig(pocketbase.Config{
		DBConnect: openDB, DataMaxOpenConns: 12, DataMaxIdleConns: 6, AuxMaxOpenConns: 3, AuxMaxIdleConns: 1,
	})
	pb.RootCmd.Use, pb.RootCmd.Short = "server2", "Ignus 2027 Server 2"
	checkTypedTimes(pb)
	addCommands(pb)

	pb.OnServe().BindFunc(func(e *core.ServeEvent) error {
		cfg, err := loadConfig()
		if err != nil {
			return err
		}
		s := newServer(e.App, cfg)
		s.addRoutes(e.Router)
		s.start()
		if cfg.ClockShift != 0 {
			fmt.Println("TEST CLOCK: this server thinks it is", s.now().In(ist).Format(typedTime))
		}
		return e.Next()
	})
	if err := pb.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
