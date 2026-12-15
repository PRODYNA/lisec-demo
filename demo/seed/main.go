package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"demo/seed/internal/migrate"
	"demo/seed/internal/telemetry"
	"demo/seed/migrations"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/urfave/cli/v3"
)

// serviceName identifies this service in its command line and telemetry.
const serviceName = "seed"

// version is "undefined" unless set when building. Go cannot change a
// constant at link time, so it is a variable:
//
//	go build -ldflags "-X main.version=1.2.3"
var version = "undefined"

// serviceFlags are the service's settings. Each one can be given on the
// command line (--topic-name) or through the environment variable derived
// from its name (TOPIC_NAME).
func serviceFlags() []cli.Flag {
	return []cli.Flag{
		stringFlag("log-format", "Log format on stdout: json or text", "json", false),
		stringFlag("auth-enabled", "Require and forward Microsoft Entra ID tokens: true or false", "false", false),
		stringFlag("auth-tenant-id", "Microsoft Entra tenant ID (with auth-enabled)", "", false),
		stringFlag("auth-audience", "Client ID of the API app registration the tokens are issued for (with auth-enabled)", "", false),
		stringFlag("auth-scope", "Scope of the service's own token for calls without a user (default: <auth-audience>/.default)", "", false),
		stringFlag("auth-allowed-clients", "Comma-separated client IDs whose app tokens the API accepts; empty: any client of the tenant", "", false),
		stringFlag("http-port", "TCP port the HTTP server listens on", "8080", false),
		stringFlag("main-path", "URL path of the seed API", "/seed/api", false),
		stringFlag("database-url", "PostgreSQL connection URL", "postgres://democomp:democomp@postgres:5432/seed?sslmode=disable", false),
		stringFlag("database-auth", "PostgreSQL authentication: password (from database-url) or azure (Microsoft Entra token of the managed identity)", "password", false),
		stringFlag("customer-api-url", "URL of the customer GraphQL API", "http://customer:8080/customer/api/graphql", false),
		stringFlag("product-api-url", "URL of the product GraphQL API", "http://product:8080/product/api/graphql", false),
		stringFlag("order-api-url", "URL of the order GraphQL API", "http://order:8080/order/api/graphql", false),
		stringFlag("pricing-api-url", "URL of the pricing GraphQL API", "http://pricing:8080/pricing/api/graphql", false),
	}
}

func main() {
	// Log in LOG_FORMAT from the first line on; telemetry.Run later adds the
	// OTLP export and reports an invalid format.
	console, _ := telemetry.ConsoleHandler()
	slog.SetDefault(slog.New(console))
	cmd := &cli.Command{
		Name:    serviceName,
		Usage:   "Demo data seeder",
		Version: version,
		Commands: []*cli.Command{
			{
				Name:  "service",
				Usage: "start the service",
				Flags: serviceFlags(),
				// Report wrong or missing settings through the JSON log below
				// instead of printing usage text.
				OnUsageError: func(_ context.Context, _ *cli.Command, err error, _ bool) error { return err },
				Action: func(_ context.Context, cmd *cli.Command) error {
					exportFlags(cmd)
					if code := telemetry.Run(serviceName, version, runMain); code != 0 {
						return cli.Exit("", code)
					}
					return nil
				},
			},
			{
				Name:  "version",
				Usage: "print the version",
				Action: func(_ context.Context, cmd *cli.Command) error {
					_, err := fmt.Fprintln(cmd.Root().Writer, version)
					return err
				},
			},
		},
	}
	if err := cmd.Run(context.Background(), os.Args); err != nil {
		slog.Error("service failed", "error", err)
		os.Exit(1)
	}
}

// envName derives a flag's environment variable: topic-name -> TOPIC_NAME.
func envName(flag string) string {
	return strings.ToUpper(strings.ReplaceAll(flag, "-", "_"))
}

func stringFlag(name, usage, value string, required bool) *cli.StringFlag {
	return &cli.StringFlag{
		Name:     name,
		Usage:    usage,
		Value:    value,
		Required: required,
		Sources:  cli.EnvVars(envName(name)),
	}
}

// exportFlags writes the resolved flag values (command line, then
// environment, then default) back to the environment the service reads.
func exportFlags(cmd *cli.Command) {
	for _, f := range cmd.Flags {
		sf, ok := f.(*cli.StringFlag)
		if !ok {
			continue
		}
		value := cmd.String(sf.Name)
		if value == "" {
			continue
		}
		os.Setenv(envName(sf.Name), value)
	}
}

type customer struct {
	Name  string `json:"name"`
	Email string `json:"email"`
	Phone string `json:"phone"`
}

type product struct {
	ProductID string `json:"productId"`
	Name      string `json:"name"`
}

type order struct {
	Email     string `json:"email"`
	ProductID string `json:"productId"`
	Amount    int    `json:"amount"`
}

type price struct {
	ID            string  `json:"id"`
	Productnumber string  `json:"productnumber"`
	Price         float64 `json:"price"`
	Defined       bool    `json:"defined"`
}

type plan struct {
	Customers []customer `json:"customers"`
	Products  []product  `json:"products"`
	Orders    []order    `json:"orders"`
}

// source holds the records the customer, product and order APIs list. They
// list active records only, so deleted ones do not count as existing data.
type source struct {
	Customers []customer
	Products  []product
	Orders    []order
}

func (s source) empty() bool {
	return len(s.Customers)+len(s.Products)+len(s.Orders) == 0
}

type api struct {
	customer string
	product  string
	order    string
	pricing  string
	client   *http.Client
}

func newPlan() (plan, error) {
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return plan{}, err
	}
	token := hex.EncodeToString(random[:])
	names := []string{"Alice", "Bruno", "Chloe", "David", "Emma"}
	items := []string{"Notebook", "Backpack", "Water bottle", "Desk lamp", "Headphones"}
	p := plan{}
	for i := range names {
		p.Customers = append(p.Customers, customer{
			Name: names[i] + " " + token[:6], Email: fmt.Sprintf("demo-%s-%d@example.test", token, i+1),
			Phone: fmt.Sprintf("+1555010%03d", i+1),
		})
		p.Products = append(p.Products, product{
			ProductID: fmt.Sprintf("DEMO-%s-%d", token, i+1), Name: items[i],
		})
	}
	for i := 0; i < 10; i++ {
		p.Orders = append(p.Orders, order{
			Email: p.Customers[i%5].Email, ProductID: p.Products[(i+i/5)%5].ProductID,
			Amount: int(random[i]%5) + 1,
		})
	}
	return p, nil
}

func (a api) query(ctx context.Context, endpoint, operation string, variables any, data any) error {
	body, err := json.Marshal(map[string]any{"query": operation, "variables": variables})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GraphQL API returned %s", resp.Status)
	}
	var result struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return err
	}
	if len(result.Errors) != 0 {
		return fmt.Errorf("GraphQL API: %s", result.Errors[0].Message)
	}
	if len(result.Data) == 0 || string(result.Data) == "null" {
		return errors.New("GraphQL API returned no data")
	}
	return json.Unmarshal(result.Data, data)
}

func (a api) waitReady(ctx context.Context) error {
	for _, endpoint := range []string{a.customer, a.product, a.order, a.pricing} {
		for {
			var data struct {
				Typename string `json:"__typename"`
			}
			err := a.query(ctx, endpoint, `{ __typename }`, nil, &data)
			if err == nil && data.Typename == "Query" {
				break
			}
			if ctx.Err() != nil {
				return fmt.Errorf("wait for %s: %w", endpoint, ctx.Err())
			}
			slog.InfoContext(ctx, "waiting for GraphQL service", "endpoint", endpoint, "error", err)
			select {
			case <-ctx.Done():
				return fmt.Errorf("wait for %s: %w", endpoint, ctx.Err())
			case <-time.After(time.Second):
			}
		}
	}
	return nil
}

// source lists the existing records through the APIs. Every service keeps its
// data in its own database, so seed cannot read their tables.
func (a api) source(ctx context.Context) (source, error) {
	var customers struct {
		Customers []customer `json:"customers"`
	}
	if err := a.query(ctx, a.customer, `{ customers { name email phone } }`, nil, &customers); err != nil {
		return source{}, fmt.Errorf("list customers: %w", err)
	}
	var products struct {
		Products []product `json:"products"`
	}
	if err := a.query(ctx, a.product, `{ products { productId name } }`, nil, &products); err != nil {
		return source{}, fmt.Errorf("list products: %w", err)
	}
	var orders struct {
		Orders []order `json:"orders"`
	}
	if err := a.query(ctx, a.order, `{ orders { email productId amount } }`, nil, &orders); err != nil {
		return source{}, fmt.Errorf("list orders: %w", err)
	}
	return source{Customers: customers.Customers, Products: products.Products, Orders: orders.Orders}, nil
}

// seed creates the records of p that are not listed yet.
func (a api) seed(ctx context.Context, p plan, listed source) error {
	for _, c := range listed.Customers {
		found := false
		for _, planned := range p.Customers {
			found = found || planned == c
		}
		if !found {
			return errors.New("source customers contain data outside the seed plan")
		}
	}
	for _, product := range listed.Products {
		found := false
		for _, planned := range p.Products {
			found = found || planned == product
		}
		if !found {
			return errors.New("source products contain data outside the seed plan")
		}
	}
	for _, o := range listed.Orders {
		found := false
		for _, planned := range p.Orders {
			found = found || planned == o
		}
		if !found {
			return errors.New("source orders contain data outside the seed plan")
		}
	}
	for _, c := range p.Customers {
		found := false
		for _, existing := range listed.Customers {
			if existing.Email == c.Email {
				if existing != c || found {
					return fmt.Errorf("seed customer conflicts with existing record")
				}
				found = true
			}
		}
		if !found {
			var result struct {
				Customer *customer `json:"createCustomer"`
			}
			err := a.query(ctx, a.customer, `mutation($name:String!,$email:String!,$phone:String!){createCustomer(name:$name,email:$email,phone:$phone){name email phone}}`, c, &result)
			if err != nil || result.Customer == nil {
				return fmt.Errorf("create customer: %w", responseError(err))
			}
		}
	}
	for _, p := range p.Products {
		found := false
		for _, existing := range listed.Products {
			if existing.ProductID == p.ProductID {
				if existing != p || found {
					return errors.New("seed product conflicts with existing record")
				}
				found = true
			}
		}
		if !found {
			var result struct {
				Product *product `json:"createProduct"`
			}
			err := a.query(ctx, a.product, `mutation($productId:String!,$name:String!){createProduct(productId:$productId,name:$name){productId name}}`, p, &result)
			if err != nil || result.Product == nil {
				return fmt.Errorf("create product: %w", responseError(err))
			}
		}
	}
	if err := a.seedPrices(ctx, p.Products); err != nil {
		return err
	}
	for _, o := range p.Orders {
		found := false
		for _, existing := range listed.Orders {
			if existing.Email == o.Email && existing.ProductID == o.ProductID {
				if existing != o || found {
					return errors.New("seed order conflicts with existing record")
				}
				found = true
			}
		}
		if !found {
			var result struct {
				Order *order `json:"createOrder"`
			}
			err := a.query(ctx, a.order, `mutation($email:String!,$productId:String!,$amount:Int!){createOrder(email:$email,productId:$productId,amount:$amount){email productId amount}}`, o, &result)
			if err != nil || result.Order == nil {
				return fmt.Errorf("create order: %w", responseError(err))
			}
		}
	}
	return nil
}

func (a api) seedPrices(ctx context.Context, products []product) error {
	selected := products[:len(products)/2]
	pending := make(map[string]float64, len(selected))
	for i, product := range selected {
		pending[product.ProductID] = float64((i+1)*10) + 0.99
	}
	for len(pending) > 0 {
		var result struct {
			Prices []price `json:"prices"`
		}
		if err := a.query(ctx, a.pricing, `{ prices { id productnumber price defined } }`, nil, &result); err != nil {
			return fmt.Errorf("list seed prices: %w", err)
		}
		for _, existing := range result.Prices {
			value, selected := pending[existing.Productnumber]
			if !selected {
				continue
			}
			if existing.ID == "" {
				return errors.New("seed price has no ID")
			}
			if existing.Defined {
				if existing.Price != value {
					return errors.New("seed price conflicts with existing record")
				}
			} else {
				var updated struct {
					Price *price `json:"updatePrice"`
				}
				err := a.query(ctx, a.pricing, `mutation($id:ID!,$price:Float!){updatePrice(id:$id,price:$price){id productnumber price defined}}`,
					map[string]any{"id": existing.ID, "price": value}, &updated)
				if err != nil || updated.Price == nil {
					return fmt.Errorf("update seed price: %w", responseError(err))
				}
				if updated.Price.ID != existing.ID || updated.Price.Productnumber != existing.Productnumber ||
					!updated.Price.Defined || updated.Price.Price != value {
					return errors.New("pricing mutation returned an unexpected seed price")
				}
			}
			delete(pending, existing.Productnumber)
		}
		if len(pending) == 0 {
			break
		}
		slog.InfoContext(ctx, "waiting for pricing product projection", "pending_prices", len(pending))
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for seed prices: %w", ctx.Err())
		case <-time.After(time.Second):
		}
	}
	return nil
}

func responseError(err error) error {
	if err != nil {
		return err
	}
	return errors.New("GraphQL mutation returned no record")
}

func env(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

var (
	errSeedInProgress = errors.New("seeding is already in progress")
	errSourceNotEmpty = errors.New("source data already exists; nothing was changed")
)

func run(ctx context.Context) error {
	conn, err := telemetry.Connect(ctx, databaseURL(), os.Getenv("DATABASE_AUTH"))
	if err != nil {
		return fmt.Errorf("connect database: %w", err)
	}
	defer conn.Close(context.Background())
	var locked bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(726912846308)`).Scan(&locked); err != nil {
		return fmt.Errorf("acquire seed lock: %w", err)
	}
	if !locked {
		return errSeedInProgress
	}
	a := api{
		customer: env("CUSTOMER_API_URL", "http://customer:8080/customer/api/graphql"),
		product:  env("PRODUCT_API_URL", "http://product:8080/product/api/graphql"),
		order:    env("ORDER_API_URL", "http://order:8080/order/api/graphql"),
		pricing:  env("PRICING_API_URL", "http://pricing:8080/pricing/api/graphql"),
		client:   &http.Client{Transport: telemetry.Transport(), Timeout: 10 * time.Second},
	}
	if err := a.waitReady(ctx); err != nil {
		return err
	}
	listed, err := a.source(ctx)
	if err != nil {
		return fmt.Errorf("check existing source data: %w", err)
	}
	var raw []byte
	var completed bool
	err = conn.QueryRow(ctx, `SELECT plan,completed FROM seed.job WHERE id=true`).Scan(&raw, &completed)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("read seed state: %w", err)
	}
	if !listed.empty() && (errors.Is(err, pgx.ErrNoRows) || completed) {
		slog.InfoContext(ctx, "source data exists; skipping seed")
		return errSourceNotEmpty
	}
	var p plan
	if listed.empty() || errors.Is(err, pgx.ErrNoRows) {
		p, err = newPlan()
		if err != nil {
			return fmt.Errorf("generate seed data: %w", err)
		}
		raw, err = json.Marshal(p)
		if err != nil {
			return err
		}
		if _, err = conn.Exec(ctx, `INSERT INTO seed.job(id,plan,completed) VALUES(true,$1,false)
			ON CONFLICT(id) DO UPDATE SET plan=EXCLUDED.plan,completed=false`, raw); err != nil {
			return fmt.Errorf("save seed plan: %w", err)
		}
	} else if err := json.Unmarshal(raw, &p); err != nil {
		return fmt.Errorf("read seed plan: %w", err)
	}
	if err := a.seed(ctx, p, listed); err != nil {
		return fmt.Errorf("seed incomplete: %w", err)
	}
	if _, err := conn.Exec(ctx, `UPDATE seed.job SET completed=true WHERE id=true`); err != nil {
		return fmt.Errorf("complete seed job: %w", err)
	}
	slog.InfoContext(ctx, "seed complete", "customers", len(p.Customers), "products", len(p.Products),
		"defined_prices", len(p.Products)/2, "orders", len(p.Orders))
	return nil
}

func routes(seed func(context.Context) error, path string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+path, func(w http.ResponseWriter, r *http.Request) {
		// Pages of this demo may seed: from this host (same-origin) or, when
		// every service has its own hostname, from a sibling host
		// (same-site, e.g. democomp.demo.example.com), which sends the
		// sign-in cookie along (credentials). Other sites may not.
		switch site := r.Header.Get("Sec-Fetch-Site"); site {
		case "", "same-origin":
		case "same-site":
			if origin := r.Header.Get("Origin"); origin != "" {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Set("Access-Control-Allow-Credentials", "true")
				w.Header().Add("Vary", "Origin")
			}
		default:
			http.Error(w, "Cross-origin seed requests are not allowed.", http.StatusForbidden)
			return
		}

		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
		defer cancel()
		telemetry.Activity(ctx, "Seed demo data", "demo", "seed", "Seed demo data")
		switch err := seed(ctx); {
		case err == nil:
			fmt.Fprintln(w, "Demo data seeded.")
		case errors.Is(err, errSourceNotEmpty):
			fmt.Fprintln(w, "Source data already exists. Nothing was changed.")
		case errors.Is(err, errSeedInProgress):
			telemetry.ActivityError(ctx)
			http.Error(w, "Seeding is already in progress.", http.StatusConflict)
		default:
			telemetry.ActivityError(ctx)
			slog.ErrorContext(ctx, "seed request failed", "error", err)
			http.Error(w, "Seeding failed. Check the seed service logs and try again.", http.StatusInternalServerError)
		}
	})
	return mux
}

// databaseURL is the seed state's database.
func databaseURL() string {
	return env("DATABASE_URL", "postgres://democomp:democomp@postgres:5432/seed?sslmode=disable")
}

// migrateDatabase brings the seed state's schema up to date. Seed runs use
// one connection each (run); the pool exists only for the migration.
func migrateDatabase(ctx context.Context) error {
	db, err := telemetry.NewPool(ctx, databaseURL(), os.Getenv("DATABASE_AUTH"))
	if err != nil {
		return fmt.Errorf("create database pool: %w", err)
	}
	defer db.Close()
	if err = migrate.Up(ctx, db, migrations.FS); err != nil {
		return fmt.Errorf("migrate database: %w", err)
	}
	return nil
}

func runMain() error {
	slog.Info("service configuration", "http_port", env("HTTP_PORT", "8080"),
		"database", telemetry.SafeURL(databaseURL()),
		"customer_api", telemetry.SafeURL(env("CUSTOMER_API_URL", "http://customer:8080/customer/api/graphql")),
		"product_api", telemetry.SafeURL(env("PRODUCT_API_URL", "http://product:8080/product/api/graphql")),
		"order_api", telemetry.SafeURL(env("ORDER_API_URL", "http://order:8080/order/api/graphql")),
		"pricing_api", telemetry.SafeURL(env("PRICING_API_URL", "http://pricing:8080/pricing/api/graphql")))
	if err := migrateDatabase(context.Background()); err != nil {
		return err
	}
	mainPath := env("MAIN_PATH", "/seed/api")
	server := &http.Server{
		Addr:              ":" + env("HTTP_PORT", "8080"),
		Handler:           routes(run, mainPath),
		ReadHeaderTimeout: 5 * time.Second,
	}
	if err := telemetry.Serve(server.Addr, telemetry.RequireAuth(server.Handler), mainPath, "POST "+mainPath); err != nil {
		slog.Error("seed service stopped", "error", err)
		return err
	}
	return nil
}
