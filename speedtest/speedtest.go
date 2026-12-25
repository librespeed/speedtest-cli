package speedtest

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/gocarina/gocsv"
	"github.com/urfave/cli/v2"

	"github.com/librespeed/speedtest-cli/defs"
	"github.com/librespeed/speedtest-cli/output"
	"github.com/librespeed/speedtest-cli/report"
)

const (
	// serverListUrl is the default remote server JSON URL
	serverListUrl = `https://librespeed.org/backend-servers/servers.php`

	defaultTelemetryLevel  = "basic"
	defaultTelemetryServer = "https://librespeed.org"
	defaultTelemetryPath   = "/results/telemetry.php"
	defaultTelemetryShare  = "/results/"

	// maxUploadSize is the largest --upload-size, in KiB: the most whose
	// byte count fits an int on a 32-bit system, just under 2 GiB. The same
	// limit holds everywhere, so an option value works on one system if it
	// works on another.
	maxUploadSize = math.MaxInt32 / 1024

	forceNothing = 0
	forceHttps   = 1
	forceHttp    = 2
)

type PingJob struct {
	Index  int
	Server defs.Server
}

type PingResult struct {
	Index int
	Ping  float64
}

// SpeedTest is the actual main function that handles the speed test(s)
func SpeedTest(c *cli.Context) error {
	// check for suppressed output flags
	var silent bool
	if c.Bool(defs.OptionSimple) || c.Bool(defs.OptionJSON) || c.Bool(defs.OptionCSV) || c.Bool(defs.OptionJSONStream) {
		output.SetQuiet(true)
		silent = true
	}

	// mixing a JSON document into a line stream would leave neither format
	// parseable on its own, so the stream conflicts with --json and --csv
	// rather than combining with them
	if c.Bool(defs.OptionJSONStream) && (c.Bool(defs.OptionJSON) || c.Bool(defs.OptionCSV)) {
		other := defs.OptionCSV
		if c.Bool(defs.OptionJSON) {
			other = defs.OptionJSON
		}
		return fmt.Errorf("incompatible options '%s' and '%s'", defs.OptionJSONStream, other)
	}
	output.SetStream(c.Bool(defs.OptionJSONStream))

	// check for debug flag
	if c.Bool(defs.OptionDebug) {
		output.SetDebug(true)
	}

	// print help
	if c.Bool(defs.OptionHelp) {
		return cli.ShowAppHelp(c)
	}

	// print version
	if c.Bool(defs.OptionVersion) {
		// The build date is one of the values a build script fills in, and a
		// build that does not set it should not be made to claim an empty one.
		// Distribution packages commonly pass the name and version without it,
		// which today prints a bare "(built on )".
		if defs.BuildDate == "" {
			output.WriteOut("%s %s\n", defs.ProgName, defs.ProgVersion)
		} else {
			output.WriteOut("%s %s (built on %s)\n", defs.ProgName, defs.ProgVersion, defs.BuildDate)
		}
		output.WriteOut("https://github.com/librespeed/speedtest-cli\n")
		output.WriteOut("Licensed under GNU Lesser General Public License v3.0\n")
		output.WriteOut("LibreSpeed\tCopyright (C) 2016-2020 Federico Dossena\n")
		output.WriteOut("librespeed-cli\tCopyright (C) 2020 Maddie Zhan\n")
		return nil
	}

	if c.String(defs.OptionSource) != "" && c.String(defs.OptionInterface) != "" {
		return fmt.Errorf("incompatible options '%s' and '%s'", defs.OptionSource, defs.OptionInterface)
	}

	// These pairs contradict each other: only one address family and one
	// scheme can be forced, and --simple would print its lines into the JSON,
	// the CSV or the event stream.
	for _, pair := range [][2]string{
		{defs.OptionIPv4, defs.OptionIPv6},
		{defs.OptionSecure, defs.OptionInsecure},
		{defs.OptionSimple, defs.OptionJSON},
		{defs.OptionSimple, defs.OptionCSV},
		{defs.OptionSimple, defs.OptionJSONStream},
	} {
		if c.Bool(pair[0]) && c.Bool(pair[1]) {
			return fmt.Errorf("incompatible options '%s' and '%s'", pair[0], pair[1])
		}
	}

	// set CSV delimiter, but not as gocsv.TagSeparator, which splits the column
	// names as well
	delimiter := csvDelimiter(c.String(defs.OptionCSVDelimiter))
	gocsv.SetCSVWriter(func(out io.Writer) *gocsv.SafeCSVWriter {
		w := gocsv.NewSafeCSVWriter(csv.NewWriter(out))
		w.Comma = delimiter
		return w
	})

	// if --csv-header is given, print the header and exit (same behavior speedtest-cli)
	if c.Bool(defs.OptionCSVHeader) {
		var rep []report.CSVReport
		b, err := gocsv.MarshalBytes(&rep)
		if err != nil {
			output.WriteError("Error generating CSV report: %s\n", err)
			return err
		}
		output.WriteOut("%s", b)
		return nil
	}

	// read telemetry settings if --share or any --telemetry option is given
	var telemetryServer defs.TelemetryServer
	telemetryJSON := c.String(defs.OptionTelemetryJSON)
	telemetryLevel := c.String(defs.OptionTelemetryLevel)
	telemetryServerString := c.String(defs.OptionTelemetryServer)
	telemetryPath := c.String(defs.OptionTelemetryPath)
	telemetryShare := c.String(defs.OptionTelemetryShare)
	if c.Bool(defs.OptionShare) || telemetryJSON != "" || telemetryLevel != "" || telemetryServerString != "" || telemetryPath != "" || telemetryShare != "" {
		if telemetryJSON != "" {
			b, err := os.ReadFile(telemetryJSON)
			if err != nil {
				output.WriteError("Cannot read %s: %s\n", telemetryJSON, err)
				return err
			}
			if err := json.Unmarshal(b, &telemetryServer); err != nil {
				output.WriteError("Error parsing %s: %s\n", telemetryJSON, err)
				return err
			}
		}

		if telemetryLevel != "" {
			telemetryServer.Level = telemetryLevel
		} else if telemetryServer.Level == "" {
			telemetryServer.Level = defaultTelemetryLevel
		}
		// An unknown level would count as disabled and share nothing.
		switch telemetryServer.Level {
		case defs.TelemetryLevelDisabled, defs.TelemetryLevelBasic, defs.TelemetryLevelFull, defs.TelemetryLevelDebug:
		default:
			output.Fatalf("Unsupported telemetry level: %s", telemetryServer.Level)
		}

		if telemetryServerString != "" {
			telemetryServer.Server = telemetryServerString
		} else if telemetryServer.Server == "" {
			telemetryServer.Server = defaultTelemetryServer
		}

		if telemetryPath != "" {
			telemetryServer.Path = telemetryPath
		} else if telemetryServer.Path == "" {
			telemetryServer.Path = defaultTelemetryPath
		}

		if telemetryShare != "" {
			telemetryServer.Share = telemetryShare
		} else if telemetryServer.Share == "" {
			telemetryServer.Share = defaultTelemetryShare
		}
	}

	if req := c.Int(defs.OptionConcurrent); req <= 0 {
		output.WriteError("Concurrent requests cannot be lower than 1: %d is given\n", req)
		return errors.New("invalid concurrent requests setting")
	}

	// The upload payload is allocated in one piece of that many KiB. The
	// size is not used where there is no upload or no payload to allocate,
	// and neither where the run only lists the servers.
	if size := c.Int(defs.OptionUploadSize); !c.Bool(defs.OptionNoUpload) && !c.Bool(defs.OptionNoPreAllocate) && !c.Bool(defs.OptionList) {
		switch {
		case size < 1:
			output.WriteError("Upload size cannot be lower than 1 KiB: %d is given\n", size)
			return errors.New("invalid upload size setting")
		case size > maxUploadSize:
			output.WriteError("Upload size cannot be more than %d KiB: %d is given\n", maxUploadSize, size)
			return errors.New("invalid upload size setting")
		}
	}

	noICMP := c.Bool(defs.OptionNoICMP)

	// HTTP requests timeout
	http.DefaultClient.Timeout = time.Duration(c.Int(defs.OptionTimeout)) * time.Second

	forceIPv4 := c.Bool(defs.OptionIPv4)
	forceIPv6 := c.Bool(defs.OptionIPv6)

	var network string
	switch {
	case forceIPv4:
		network = "ip4"
	case forceIPv6:
		network = "ip6"
	default:
		network = "ip"
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	// tune connection pool for concurrent speed tests
	concurrent := c.Int(defs.OptionConcurrent)
	transport.MaxIdleConnsPerHost = concurrent + 2
	transport.MaxConnsPerHost = concurrent + 2

	if caCertFileName := c.String(defs.OptionCACert); caCertFileName != "" {
		caCert, err := os.ReadFile(caCertFileName)
		if err != nil {
			return err
		}
		caCertPool := x509.NewCertPool()
		// An empty pool would fail every HTTPS request for an unknown
		// authority, unless verification is off and the pool is not used.
		if !caCertPool.AppendCertsFromPEM(caCert) && !c.Bool(defs.OptionSkipCertVerify) {
			return fmt.Errorf("no usable PEM certificate found in %s", caCertFileName)
		}

		transport.TLSClientConfig = &tls.Config{
			InsecureSkipVerify: c.Bool(defs.OptionSkipCertVerify),
			RootCAs:            caCertPool,
		}
	} else {
		transport.TLSClientConfig = &tls.Config{
			InsecureSkipVerify: c.Bool(defs.OptionSkipCertVerify),
		}
	}

	dialer := &net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	// bind to source IP address if given
	if src := c.String(defs.OptionSource); src != "" {
		var err error
		dialer, err = newDialerAddressBound(src, network)
		if err != nil {
			return err
		}
	}

	// bind to interface if given
	iface := c.String(defs.OptionInterface)
	fwmark := c.Int(defs.OptionFwmark)

	if iface != "" || fwmark > 0 {
		var err error
		dialer, err = boundDialer(dialer, iface, fwmark)
		if err != nil {
			return err
		}
		// ICMP ping does not support interface binding.
		noICMP = true
	}

	// enforce if ipv4/ipv6 is forced
	var dialContext func(context.Context, string, string) (net.Conn, error)
	switch {
	case forceIPv4:
		dialContext = func(ctx context.Context, network, address string) (conn net.Conn, err error) {
			return dialer.DialContext(ctx, "tcp4", address)
		}
	case forceIPv6:
		dialContext = func(ctx context.Context, network, address string) (conn net.Conn, err error) {
			return dialer.DialContext(ctx, "tcp6", address)
		}
	default:
		dialContext = dialer.DialContext
	}

	// set default HTTP client's Transport to the one that binds the source address
	// this is modified from http.DefaultTransport
	transport.DialContext = dialContext
	pt, err := newProtoTransport(c.String(defs.OptionHTTPVersion), transport, network, dialer, http.DefaultClient.Timeout)
	if err != nil {
		return err
	}
	http.DefaultClient.Transport = pt
	activeTransport = pt
	defer pt.closeQUIC()
	// telemetry stays on TCP, even when it shares a host with a test server
	telemetryClient = &http.Client{Transport: sanitizingTransport{pt.base}, Timeout: http.DefaultClient.Timeout}

	// no scheme is forced by default
	// force https if --secure is given
	// else force http if --insecure is given
	var forceScheme int = forceNothing
	if c.Bool(defs.OptionSecure) {
		forceScheme = forceHttps
	} else if c.Bool(defs.OptionInsecure) {
		forceScheme = forceHttp
	}

	// load server list
	var servers []defs.Server
	if str := c.String(defs.OptionLocalJSON); str != "" {
		switch str {
		case "-":
			// load server list from stdin
			output.WriteUI("Using local JSON server list from stdin\n")
			servers, err = getLocalServersReader(forceScheme, os.Stdin, c.IntSlice(defs.OptionExclude), c.IntSlice(defs.OptionServer), !c.Bool(defs.OptionList))
		default:
			// load server list from local JSON file
			output.WriteUI("Using local JSON server list: %s\n", str)
			servers, err = getLocalServers(forceScheme, str, c.IntSlice(defs.OptionExclude), c.IntSlice(defs.OptionServer), !c.Bool(defs.OptionList))
		}
	} else {
		// fetch the server list JSON and parse it into the `servers` array
		serverUrl := serverListUrl
		if str := c.String(defs.OptionServerJSON); str != "" {
			serverUrl = str
		}
		output.WriteUI("Retrieving server list from %s\n", serverUrl)

		servers, err = getServerList(forceScheme, serverUrl, c.IntSlice(defs.OptionExclude), c.IntSlice(defs.OptionServer), !c.Bool(defs.OptionList))

		if err != nil {
			output.WriteUI("Retry with /.well-known/librespeed\n")
			servers, err = getServerList(forceScheme, wellKnownServerURL(serverUrl), c.IntSlice(defs.OptionExclude), c.IntSlice(defs.OptionServer), !c.Bool(defs.OptionList))
		}
	}
	if err != nil {
		output.WriteError("Error when fetching server list: %s\n", output.Sanitize(err.Error()))
		return err
	}
	for _, s := range servers {
		if u, err := s.GetURL(); err == nil {
			pt.addServer(u.Host)
		}
	}

	// if --list is given, list all the servers fetched and exit
	if c.Bool(defs.OptionList) {
		for _, svr := range servers {
			var sponsorMsg string
			if svr.Sponsor() != "" {
				sponsorMsg = fmt.Sprintf(" [Sponsor: %s]", output.Sanitize(svr.Sponsor()))
			}
			// --list goes to stdout, so a newline smuggled into a server name
			// would forge an entry for anything parsing it
			output.WriteOut("%d: %s (%s) %s\n", svr.ID, output.Sanitize(svr.Name), output.Sanitize(svr.Server), sponsorMsg)
		}
		return nil
	}

	// From here on the requests go to the test servers and, with telemetry
	// on, to its server. Under --secure a redirect may not take any of them
	// from HTTPS to plain HTTP. A telemetry server given with http:// is
	// still used as given, and the server list was fetched the way its own
	// URL says, which --secure leaves alone.
	if forceScheme == forceHttps {
		// undone when the run ends, so that the policy does not stay on
		// the client the whole process shares
		defer func(old func(*http.Request, []*http.Request) error) {
			http.DefaultClient.CheckRedirect = old
		}(http.DefaultClient.CheckRedirect)
		http.DefaultClient.CheckRedirect = refuseDowngrade
		// telemetry has a client of its own, made for this run
		telemetryClient.CheckRedirect = refuseDowngrade
	}

	// if --server is given, do speed tests with all of them
	if len(c.IntSlice(defs.OptionServer)) > 0 {
		return doSpeedTest(c, servers, telemetryServer, network, silent, noICMP)
	} else {
		// else select the fastest server from the list
		output.WriteUI("Selecting the fastest server based on ping\n")

		var wg sync.WaitGroup
		jobs := make(chan PingJob, len(servers))
		results := make(chan PingResult, len(servers))

		// spawn 10 concurrent pingers
		for i := 0; i < 10; i++ {
			go pingWorker(jobs, results, &wg, c.String(defs.OptionSource), network, noICMP)
		}

		// send ping jobs to workers
		for idx, server := range servers {
			wg.Add(1)
			jobs <- PingJob{Index: idx, Server: server}
		}
		close(jobs)

		pingList := collectPings(results, &wg)

		if len(pingList) == 0 {
			output.Fatal("No server is currently available, please try again later.")
		}

		// get the fastest server's index in the `servers` array
		var serverIdx int
		for idx, newPing := range pingList {
			oldPing, ok := pingList[serverIdx]

			if ok {
				if newPing > 0 && newPing <= oldPing {
					serverIdx = idx
				}
			} else {
				serverIdx = idx
			}
		}

		// do speed test on the server
		return doSpeedTest(c, []defs.Server{servers[serverIdx]}, telemetryServer, network, silent, noICMP)
	}
}

// csvDelimiter is the character that value stands for: the first one after any
// leading spaces, or a tab or a space if there is nothing else. A value with
// none of these counts as not given.
func csvDelimiter(value string) rune {
	if r := []rune(strings.TrimSpace(value)); len(r) > 0 {
		return r[0]
	}
	for _, r := range value {
		if r == '\t' || r == ' ' {
			return r
		}
	}
	return ','
}

// collectPings gathers the ping of every server that answered. It reads the
// results until the workers are done and the channel is closed, so a result
// that is still in the channel when the last worker finishes is not lost.
func collectPings(results chan PingResult, wg *sync.WaitGroup) map[int]float64 {
	go func() {
		wg.Wait()
		close(results)
	}()

	pingList := make(map[int]float64)
	for result := range results {
		pingList[result.Index] = result.Ping
	}
	return pingList
}

func pingWorker(jobs <-chan PingJob, results chan<- PingResult, wg *sync.WaitGroup, srcIp, network string, noICMP bool) {
	for job := range jobs {
		server := job.Server
		// get the URL of the speed test server from the JSON
		u, err := server.GetURL()
		if err != nil {
			output.WriteDebug("Server URL is invalid for %s (%s), skipping\n", output.Sanitize(server.Name), output.Sanitize(server.Server))
			wg.Done()
			continue
		}

		// check the server is up by accessing the ping URL and checking its returned value == empty and status code == 200
		if server.IsUp() {
			// skip ICMP if option given
			server.NoICMP = noICMP

			// if server is up, get ping
			ping, _, err := server.ICMPPingAndJitter(1, srcIp, network)
			if err != nil {
				output.WriteDebug("Can't ping server %s (%s), skipping\n", output.Sanitize(server.Name), output.Sanitize(u.Hostname()))
				wg.Done()
				continue
			}
			// return result
			results <- PingResult{Index: job.Index, Ping: ping}
			wg.Done()
		} else {
			output.WriteDebug("Server %s (%s) doesn't seem to be up, skipping\n", output.Sanitize(server.Name), output.Sanitize(u.Hostname()))
			wg.Done()
		}
	}
}

// wellKnownServerURL builds the /.well-known/librespeed URL from a server
// list URL's origin. Appending to the full URL (e.g.
// .../servers.php/.well-known/librespeed) would always 404; the discovery
// endpoint lives at the site root. Falls back to appending the path when the
// URL cannot be parsed or has no origin.
func wellKnownServerURL(serverURL string) string {
	u, err := url.Parse(serverURL)
	if err == nil && u.Scheme != "" && u.Host != "" {
		return u.Scheme + "://" + u.Host + "/.well-known/librespeed"
	}
	return serverURL + "/.well-known/librespeed"
}

// refuseDowngrade is the redirect policy under --secure: a server asked over
// HTTPS may not send the client on to plain HTTP. The limit of ten redirects
// is the one Go applies when no policy is set.
func refuseDowngrade(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	if via[len(via)-1].URL.Scheme == "https" && req.URL.Scheme != "https" {
		return errors.New("the server redirected to plain HTTP, which --secure does not allow")
	}
	return nil
}

// getServerList fetches the server JSON from a remote server
func getServerList(forceScheme int, serverList string, excludes, specific []int, filter bool) ([]defs.Server, error) {
	// --exclude and --server cannot be used at the same time
	if len(excludes) > 0 && len(specific) > 0 {
		return nil, errors.New("either --exclude or --server can be used")
	}

	// getting the server list from remote
	var servers []defs.Server
	req, err := http.NewRequest(http.MethodGet, serverList, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", defs.UserAgent)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}

	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if err := json.Unmarshal(b, &servers); err != nil {
		return nil, err
	}

	return preprocessServers(servers, forceScheme, excludes, specific, filter)
}

// getLocalServersReader loads the server JSON from an io.Reader
func getLocalServersReader(forceScheme int, reader io.ReadCloser, excludes, specific []int, filter bool) ([]defs.Server, error) {
	defer reader.Close()

	var servers []defs.Server

	b, err := io.ReadAll(reader)
	if err != nil {
		return nil, err
	}

	if err := json.Unmarshal(b, &servers); err != nil {
		return nil, err
	}

	return preprocessServers(servers, forceScheme, excludes, specific, filter)
}

// getLocalServers loads the server JSON from a local file
func getLocalServers(forceScheme int, jsonFile string, excludes, specific []int, filter bool) ([]defs.Server, error) {
	f, err := os.OpenFile(jsonFile, os.O_RDONLY, 0644)
	if err != nil {
		return nil, err
	}
	return getLocalServersReader(forceScheme, f, excludes, specific, filter)
}

// preprocessServers makes some needed modifications to the servers fetched
func preprocessServers(servers []defs.Server, forceScheme int, excludes, specific []int, filter bool) ([]defs.Server, error) {
	for i := range servers {
		u, err := servers[i].GetURL()
		if err != nil {
			return nil, err
		}

		// if no scheme is defined, use http as default, or https when --secure is given in cli options,
		// of http if --insecure is given in cli options
		// if the scheme is predefined and neither --secure nor --insecure is not given, we will use it as-is
		if forceScheme == forceHttps {
			u.Scheme = "https"
		} else if forceScheme == forceHttp {
			u.Scheme = "http"
		} else if u.Scheme == "" {
			// if `secure` is not used and no scheme is defined, use http
			u.Scheme = "http"
		}

		// modify the server struct in the array in place
		servers[i].Server = u.String()
	}

	if len(excludes) > 0 && len(specific) > 0 {
		return nil, errors.New("either --exclude or --specific can be used")
	}

	if filter {
		// exclude servers from --exclude
		if len(excludes) > 0 {
			var ret []defs.Server
			for _, server := range servers {
				if contains(excludes, server.ID) {
					continue
				}
				ret = append(ret, server)
			}
			return ret, nil
		}

		// use only servers from --server
		// special value -1 will test all servers
		if len(specific) > 0 && !contains(specific, -1) {
			var ret []defs.Server
			for _, server := range servers {
				if contains(specific, server.ID) {
					ret = append(ret, server)
				}
			}
			if len(ret) == 0 {
				error_message := fmt.Sprintf("specified server(s) not found: %v", specific)
				return nil, errors.New(error_message)
			}
			return ret, nil
		}
	}

	return servers, nil
}

// contains is a helper function to check if an int is in an int array
func contains(arr []int, val int) bool {
	for _, v := range arr {
		if v == val {
			return true
		}
	}
	return false
}

// boundDialer returns a dialer bound to iface and marked with fwmark. It
// keeps the source address of the dialer given: --source can be combined
// with --fwmark.
func boundDialer(dialer *net.Dialer, iface string, fwmark int) (*net.Dialer, error) {
	bound, err := newDialerInterfaceOrFwmarkBound(iface, fwmark)
	if err != nil {
		return nil, err
	}
	bound.LocalAddr = dialer.LocalAddr
	return bound, nil
}

func newDialerAddressBound(src string, network string) (dialer *net.Dialer, err error) {
	// first we parse the IP to see if it's valid
	addr, err := net.ResolveIPAddr(network, src)
	if err != nil {
		if strings.Contains(err.Error(), "no suitable address") {
			if network == "ip6" {
				output.WriteError("Address %s is not a valid IPv6 address\n", src)
			} else {
				output.WriteError("Address %s is not a valid IPv4 address\n", src)
			}
		} else {
			output.WriteError("Error parsing source IP: %s\n", err)
		}
		return nil, err
	}

	output.WriteDebug("Using %s as source IP\n", src)
	localTCPAddr := &net.TCPAddr{IP: addr.IP}

	defaultDialer := &net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
	}

	defaultDialer.LocalAddr = localTCPAddr
	return defaultDialer, nil
}
