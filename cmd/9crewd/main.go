package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/Kubyer/nine-crew/internal/forecast"
	"github.com/Kubyer/nine-crew/internal/kernel"
	"github.com/Kubyer/nine-crew/internal/mcp"
	"github.com/Kubyer/nine-crew/internal/ninep"
	"github.com/Kubyer/nine-crew/internal/server"
)

func main() {
	args := os.Args[1:]
	sub := "serve"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub = args[0]
		args = args[1:]
	}

	switch sub {
	case "serve":
		if err := runServe(args); err != nil {
			log.Fatalf("9crewd serve: %v", err)
		}
	case "ctl":
		if err := runCtl(args); err != nil {
			fmt.Fprintf(os.Stderr, "9crewd ctl: %v\n", err)
			os.Exit(1)
		}
	case "mcp-stdio":
		if err := runMCPStdio(args); err != nil {
			log.Fatalf("9crewd mcp-stdio: %v", err)
		}
	case "-h", "--help", "help":
		printUsage()
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand %q\n\n", sub)
		printUsage()
		os.Exit(2)
	}
}

func printUsage() {
	fmt.Fprintln(os.Stderr, `9crewd — Plan 9 9P2000.L control daemon for autonomous Kiro agents

Usage:
  9crewd [serve] [flags]               Start 9P2000.L UDS + OTel SQLite + HTTP/WS server
  9crewd ctl <ls|cat|write> <path>     Speak binary 9P2000.L directly over NINECREW_9P_SOCK
  9crewd mcp-stdio                     Run JSON-RPC 2.0 MCP server over stdin/stdout`)
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func defaultAddr() string {
	if v := strings.TrimSpace(os.Getenv("NINECREW_ADDR")); v != "" {
		return v
	}
	if p := strings.TrimSpace(os.Getenv("PORT")); p != "" {
		return "127.0.0.1:" + p
	}
	return "127.0.0.1:9090"
}

func resolveWebDir(explicit string) string {
	if explicit != "" {
		return explicit
	}
	candidates := []string{"web/dist", "../web/dist"}
	if exe, err := os.Executable(); err == nil {
		exeDir := filepath.Dir(exe)
		candidates = append(candidates,
			filepath.Join(exeDir, "web/dist"),
			filepath.Join(exeDir, "../web/dist"),
		)
	}
	for _, c := range candidates {
		if _, err := os.Stat(filepath.Join(c, "index.html")); err == nil {
			return c
		}
	}
	return "web/dist"
}

func runServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	addr := fs.String("addr", defaultAddr(), "HTTP/WebSocket listen address")
	sock9p := fs.String("9p-sock", envOr("NINECREW_9P_SOCK", "/tmp/9crew-9p.sock"), "9P2000.L Unix socket path")
	sockForecast := fs.String("forecast-sock", envOr("NINECREW_FORECAST_SOCK", forecast.DefaultSockPath), "Python ML forecaster Unix socket path")
	dbPath := fs.String("db", envOr("NINECREW_DB", "data/9crew.db"), "SQLite OTel store path")
	webDir := fs.String("web-dir", envOr("NINECREW_WEB_DIR", ""), "Path to built web/dist SPA")
	kiroDir := fs.String("kiro-dir", envOr("NINECREW_KIRO_DIR", ".kiro"), "Path to .kiro workspace directory")
	_ = fs.Parse(args)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	k, err := kernel.New(kernel.Config{
		NinePSockPath:    *sock9p,
		ForecastSockPath: *sockForecast,
		DBPath:           *dbPath,
		KiroDir:          *kiroDir,
	})
	if err != nil {
		return err
	}
	defer k.Close()

	ninepErrCh, err := k.Start(ctx)
	if err != nil {
		return err
	}

	httpSrv := server.New(k, resolveWebDir(*webDir))
	log.Printf("9crewd listening: http=%s 9p_uds=%s forecast_uds=%s db=%s",
		*addr, *sock9p, *sockForecast, *dbPath)

	httpErrCh := make(chan error, 1)
	go func() {
		httpErrCh <- httpSrv.ListenAndServe(ctx, *addr)
	}()

	select {
	case <-ctx.Done():
		return nil
	case err := <-ninepErrCh:
		return err
	case err := <-httpErrCh:
		return err
	}
}

func runCtl(args []string) error {
	sock := envOr("NINECREW_9P_SOCK", "/tmp/9crew-9p.sock")
	fs := flag.NewFlagSet("ctl", flag.ContinueOnError)
	fs.StringVar(&sock, "sock", sock, "9P2000.L Unix socket path")
	longFlag := fs.Bool("l", false, "long listing")
	if err := fs.Parse(args); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) < 2 {
		return fmt.Errorf("usage: 9crewd ctl <ls|cat|write> <path> [data]")
	}
	op := rest[0]
	target := rest[1]

	cli, err := ninep.Dial(sock, nil)
	if err != nil {
		return fmt.Errorf("dial %s: %w", sock, err)
	}
	defer cli.Close()

	switch op {
	case "ls":
		entries, _, err := cli.List(target)
		if err != nil {
			return err
		}
		for _, e := range entries {
			suffix := ""
			if e.IsDir {
				suffix = "/"
			}
			if *longFlag {
				st, _, sErr := cli.Stat(e.Path)
				if sErr == nil {
					mode := "r--"
					if st.IsDir {
						mode = "dr-x"
					} else if st.Writable {
						mode = "rw-"
					}
					fmt.Printf("%s\t%d\t%s%s\n", mode, st.Size, e.Name, suffix)
					continue
				}
			}
			fmt.Printf("%s%s\n", e.Name, suffix)
		}
		return nil

	case "cat":
		data, _, err := cli.Read(target)
		if err != nil {
			return err
		}
		_, err = os.Stdout.Write(data)
		if err == nil && len(data) > 0 && data[len(data)-1] != '\n' {
			_, err = fmt.Println()
		}
		return err

	case "write":
		var payload []byte
		if len(rest) >= 3 {
			payload = []byte(strings.Join(rest[2:], " "))
		} else {
			var rErr error
			payload, rErr = io.ReadAll(os.Stdin)
			if rErr != nil {
				return rErr
			}
		}
		n, _, err := cli.Write(target, payload)
		if err != nil {
			return err
		}
		fmt.Printf("wrote %d bytes to %s\n", n, ninep.CleanPath(target))
		return nil

	default:
		return fmt.Errorf("unknown ctl subcommand %q (expected ls, cat, or write)", op)
	}
}

func runMCPStdio(_ []string) error {
	sock9p := envOr("NINECREW_9P_SOCK", "/tmp/9crew-9p.sock")
	sockForecast := envOr("NINECREW_FORECAST_SOCK", forecast.DefaultSockPath)
	addr := defaultAddr()
	dbPath := envOr("NINECREW_DB", "data/9crew.db")
	kiroDir := envOr("NINECREW_KIRO_DIR", ".kiro")

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	backend := mcp.NewLiveBackend(sock9p, addr, sockForecast, nil)
	backend.FallbackInit = func() *kernel.Kernel {
		fb, _ := kernel.New(kernel.Config{
			NinePSockPath:    sock9p,
			ForecastSockPath: sockForecast,
			DBPath:           dbPath,
			KiroDir:          kiroDir,
		})
		return fb
	}
	defer backend.Close()

	srv := mcp.NewServer(backend)
	return srv.Serve(ctx, os.Stdin, os.Stdout)
}
