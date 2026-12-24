// Trunkline monitors call center telephony servers.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"trunkline/internal/agent"
	"trunkline/internal/api"
	"trunkline/internal/demo"
	"trunkline/internal/engine"
	"trunkline/internal/loadtest"
	"trunkline/internal/store"
	"trunkline/internal/tlspin"
	"trunkline/web"
)

// version is set when a release is built.
var version = "dev"

const usage = `Trunkline monitors call center telephony servers.

  trunkline server      run the monitoring server and web interface
  trunkline agent       run on a telephony server: forwards SIP, reports load and queues
  trunkline check       look for setup problems on this machine; run it with sudo
  trunkline password    set a user's password (reads TRUNKLINE_PASSWORD), or turn off a lost phone code
  trunkline loadtest    let Asterisk make test calls to this machine only, step by step
  trunkline version     print the version

Add -h to a command for its options.
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var err error
	switch os.Args[1] {
	case "server":
		err = server(ctx, os.Args[2:])
	case "agent":
		err = runAgent(ctx, os.Args[2:])
	case "check":
		if agent.NewCheck(os.Stdout).All() > 0 {
			os.Exit(1)
		}
	case "loadtest":
		err = runLoadTest(ctx, os.Args[2:])
	case "version", "-version", "--version":
		fmt.Println("trunkline", version)
	case "can-listen": // used by install.sh
		var l net.Listener
		if l, err = net.Listen("tcp", strings.Join(os.Args[2:], "")); err == nil {
			l.Close()
		}
	case "password":
		err = password(os.Args[2:])
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "trunkline:", err)
		os.Exit(1)
	}
}

func server(ctx context.Context, args []string) error {
	f := flag.NewFlagSet("server", flag.ExitOnError)
	addr := f.String("http", "127.0.0.1:8080", "address of the web interface; :8080 opens it to other machines")
	hepAddr := f.String("hep", "", "also accept unencrypted HEP3 (UDP and TCP) on this address, such as :9060; agents do not need it")
	dbPath := f.String("db", "data/trunkline.db", "database file")
	cert := f.String("tls-cert", "", "TLS certificate file")
	key := f.String("tls-key", "", "TLS key file")
	selfSigned := f.Bool("self-signed", false, "make a TLS certificate and keep it beside the database; agents check its fingerprint")
	proxy := f.Bool("trust-proxy", false, "read the client address and https state from X-Forwarded headers; only behind your own reverse proxy")
	traces := f.Int("keep-traces", 14, "days to keep SIP traces")
	cdrs := f.Int("keep-calls", 180, "days to keep call records and load history")
	activity := f.Int("keep-activity", 365, "days to keep the record of who viewed and changed what")
	maxCall := f.Duration("max-call", 6*time.Hour, "close an answered call with no hang-up after this long")
	keepAuth := f.Bool("keep-auth", false, "store digest responses in traces instead of blanking them")
	require := f.Bool("require-phone-code", false, "make every user set up the second sign-in step")
	isDemo := f.Bool("demo", false, "fill the server with generated traffic")
	history := f.Duration("demo-history", 24*time.Hour, "how much past traffic the demo generates")
	f.Parse(args)

	if err := os.MkdirAll(filepath.Dir(*dbPath), 0o750); err != nil {
		return err
	}
	db, err := store.Open(*dbPath)
	if err != nil {
		return err
	}
	defer db.Close()
	company := "My company"
	if *isDemo {
		company = "" // the demo brings its own
	}
	pw, err := api.EnsureAdmin(db, os.Getenv("TRUNKLINE_ADMIN_PASSWORD"), company)
	if err != nil {
		return fmt.Errorf("creating the first admin: %w", err)
	}
	if pw != "" && os.Getenv("TRUNKLINE_ADMIN_PASSWORD") == "" {
		fmt.Printf("\n  First start. Sign in as  admin  with password  %s\n  Change it under Settings.\n\n", pw)
	}
	eng, err := engine.New(db, *maxCall)
	if err != nil {
		return err
	}
	eng.KeepAuth = *keepAuth
	if *hepAddr != "" {
		if err := eng.Listen(ctx, *hepAddr); err != nil {
			return fmt.Errorf("opening the capture port: %w", err)
		}
	}
	pin := ""
	if *selfSigned {
		if *cert != "" {
			return errors.New("use either -self-signed or -tls-cert")
		}
		dir := filepath.Dir(*dbPath)
		*cert, *key = filepath.Join(dir, "tls-cert.pem"), filepath.Join(dir, "tls-key.pem")
		if pin, err = tlspin.Ensure(*cert, *key); err != nil {
			return fmt.Errorf("making the TLS certificate: %w", err)
		}
	}
	dist, _ := fs.Sub(web.Dist, "dist")
	_, hepPort, _ := net.SplitHostPort(*hepAddr)
	// In a container the program listens on every address inside it. What counts
	// is where Docker publishes the port, which compose.yaml passes on.
	reach, docker := os.LookupEnv("TRUNKLINE_PUBLISHED")
	if reach = net.JoinHostPort(strings.Trim(reach, "[]"), "0"); !docker {
		reach = *addr
	}
	s := &api.Server{DB: db, Engine: eng, Web: dist, TrustProxy: *proxy, Demo: *isDemo, HEPPort: hepPort, Pin: pin, Version: version, RequireTOTP: *require, LocalOnly: loopback(reach), Docker: docker}
	srv := &http.Server{Addr: *addr, Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}

	done := make(chan struct{})
	start := func() { go func() { eng.Run(ctx); close(done) }() }
	if *isDemo {
		sim, fresh, err := demo.Setup(db, eng)
		if err != nil {
			return err
		}
		h := *history
		if !fresh {
			h = 0
		}
		go func() {
			if err := sim.Run(ctx, h, func() {
				start()
				slog.Info("demo traffic is ready")
				if err := s.CheckAlerts(time.Now()); err != nil {
					slog.Error("checking alerts", "err", err)
				}
			}); err != nil {
				slog.Error("demo", "err", err)
			}
		}()
	} else {
		start()
	}
	go s.RunAlerts(ctx)
	go func() {
		for {
			if err := db.Purge(ctx, time.Now(), time.Duration(*traces)*24*time.Hour, time.Duration(*cdrs)*24*time.Hour, time.Duration(*activity)*24*time.Hour); err != nil && ctx.Err() == nil {
				slog.Error("removing old data", "err", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Hour):
			}
		}
	}()
	go func() {
		var last int64
		for range time.Tick(time.Minute) {
			if d := eng.Stats.Dropped.Load(); d > last {
				slog.Warn("capture data arrived faster than it could be saved", "dropped", d-last)
				last = d
			}
		}
	}()
	go func() {
		<-ctx.Done()
		c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(c)
	}()
	// With an address of its own on the network, it still answers on this
	// machine, so that an agent here keeps working when that address changes.
	if h, port, _ := net.SplitHostPort(*addr); net.ParseIP(h) != nil && !net.ParseIP(h).IsUnspecified() && !loopback(*addr) {
		l, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", port))
		if err != nil {
			slog.Warn("cannot answer on 127.0.0.1 as well", "err", err)
		} else if *cert != "" {
			go srv.ServeTLS(l, *cert, *key)
		} else {
			go srv.Serve(l)
		}
	}
	slog.Info("listening", "web", *addr, "hep", *hepAddr)
	if *cert != "" {
		err = srv.ListenAndServeTLS(*cert, *key)
	} else {
		err = srv.ListenAndServe()
	}
	if !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
	}
	return nil
}

// loopback tells whether an address can only be reached from this machine.
func loopback(addr string) bool {
	h, _, err := net.SplitHostPort(addr)
	ip := net.ParseIP(h)
	return err == nil && (h == "localhost" || ip != nil && ip.IsLoopback())
}

func runAgent(ctx context.Context, args []string) error {
	f := flag.NewFlagSet("agent", flag.ExitOnError)
	srv := f.String("server", os.Getenv("TRUNKLINE_SERVER"), "address of the web interface, such as https://monitor.example.com")
	listen := f.String("hep-listen", "127.0.0.1:9060", "where the HEP export of Asterisk (hep.conf) or Kamailio (siptrace) arrives; empty to turn off")
	ports := f.String("sniff", "", "capture SIP from the network on these ports instead, separated by commas; needs root")
	ami := f.String("ami", "", "Asterisk manager address, such as 127.0.0.1:5038, for queue figures")
	pin := f.String("pin", os.Getenv("TRUNKLINE_PIN"), "fingerprint of the server's self-signed certificate")
	f.Parse(args)
	c := agent.Config{Server: *srv, Pin: *pin, Listen: *listen, Key: os.Getenv("TRUNKLINE_KEY"),
		AMI: agent.AMIConfig{Addr: *ami, User: os.Getenv("AMI_USER"), Secret: os.Getenv("AMI_SECRET")}}
	if c.AMI.Addr == "" && c.AMI.User != "" {
		c.AMI.Addr = "127.0.0.1:5038"
	}
	if *srv == "" || c.Key == "" {
		return errors.New("set -server and the TRUNKLINE_KEY environment variable")
	}
	if u, err := url.Parse(*srv); err != nil || u.Host == "" {
		return errors.New("-server must be a full address, such as https://monitor.example.com")
	} else if ip := net.ParseIP(u.Hostname()); u.Scheme != "https" && u.Hostname() != "localhost" && !ip.IsLoopback() {
		slog.Warn("the server address is not https, so SIP and the key travel unencrypted")
	}
	if *ports != "" {
		c.Listen = "" // both at once would record every message twice
		for _, p := range strings.Split(*ports, ",") {
			n, err := strconv.ParseUint(strings.TrimSpace(p), 10, 16)
			if err != nil || n == 0 {
				return fmt.Errorf("%q is not a port", p)
			}
			c.Ports = append(c.Ports, uint16(n))
		}
	}
	return agent.Run(ctx, c)
}

func password(args []string) error {
	f := flag.NewFlagSet("password", flag.ExitOnError)
	dbPath := f.String("db", "data/trunkline.db", "database file")
	user := f.String("user", "admin", "username")
	clear := f.Bool("clear-phone-code", false, "turn off the second sign-in step instead, for a lost phone")
	f.Parse(args)
	if *clear {
		db, err := store.Open(*dbPath)
		if err != nil {
			return err
		}
		defer db.Close()
		var id int64
		if err := db.QueryRow(`SELECT id FROM users WHERE username=?`, *user).Scan(&id); err != nil {
			return fmt.Errorf("there is no user called %q", *user)
		}
		if err := api.ClearTOTP(db, id); err != nil {
			return err
		}
		fmt.Println("The phone code is off. The password still works.")
		return api.Record(db, *user, "this machine", "Phone code turned off from the command line", "")
	}
	h, err := api.HashPassword(*user, os.Getenv("TRUNKLINE_PASSWORD"))
	if err != nil {
		return fmt.Errorf("TRUNKLINE_PASSWORD: %w", err)
	}
	db, err := store.Open(*dbPath)
	if err != nil {
		return err
	}
	defer db.Close()
	res, err := db.Exec(`UPDATE users SET pass_hash=? WHERE username=?`, h, *user)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("there is no user called %q", *user)
	}
	_, err = db.Exec(`DELETE FROM sessions WHERE user_id=(SELECT id FROM users WHERE username=?)`, *user)
	if err != nil {
		return err
	}
	fmt.Println("Password changed.")
	return api.Record(db, *user, "this machine", "Password set from the command line", "")
}

func runLoadTest(ctx context.Context, args []string) error {
	c := loadtest.Config{Out: os.Stdout, Run: loadtest.Console}
	f := flag.NewFlagSet("loadtest", flag.ExitOnError)
	f.IntVar(&c.Max, "max", 20, "calls at once in the last step, up to 500")
	f.DurationVar(&c.Step, "step", time.Minute, "how long each step lasts")
	f.StringVar(&c.Watch, "watch", "", "a web page on this machine that has to stay fast, such as https://example.com")
	f.Float64Var(&c.MaxCPU, "max-cpu", 70, "stop when the whole machine is busier than this, in percent")
	f.Float64Var(&c.MinFree, "min-memory", 1000, "stop when less memory than this is free, in MB")
	f.StringVar(&c.Endpoint, "endpoint", "", "the PJSIP endpoint to call through; it is not changed (default: the first one)")
	f.StringVar(&c.DB, "db", "/var/lib/trunkline/trunkline.db", "Trunkline's database, only read, to compare the calls")
	f.StringVar(&c.Spool, "spool", "/var/spool/asterisk", "Asterisk's spool folder")
	f.BoolVar(&c.Busy, "during-calls", false, "run although other calls are in progress")
	f.Parse(args)
	// A closed terminal or a pipe that ends must hang up the calls too.
	signal.Ignore(syscall.SIGPIPE)
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGHUP)
	defer stop()
	return loadtest.Run(ctx, c)
}
