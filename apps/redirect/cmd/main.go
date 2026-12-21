package main

import (
	"context"
	"net/http"
	"time"

	"github.com/antinvestor/service-files/internal/apierror"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/antinvestor/service-files/apps/redirect/config"
	redirectpb "github.com/antinvestor/service-files/apps/redirect/gen/redirect/v1"
	"github.com/antinvestor/service-files/apps/redirect/gen/redirect/v1/redirectv1connect"
	"github.com/antinvestor/service-files/apps/redirect/service/analytics"
	"github.com/antinvestor/service-files/apps/redirect/service/business"
	"github.com/antinvestor/service-files/apps/redirect/service/handler"
	"github.com/antinvestor/service-files/apps/redirect/service/models"
	"github.com/antinvestor/service-files/apps/redirect/service/queue"
	"github.com/antinvestor/service-files/apps/redirect/service/repository"
	"github.com/antinvestor/service-files/apps/redirect/service/trustage"
	"github.com/pitabwire/frame/v3"
	frameclient "github.com/pitabwire/frame/v3/client"
	fconfig "github.com/pitabwire/frame/v3/config"
	"github.com/pitabwire/frame/v3/datastore"
	connectinterceptors "github.com/pitabwire/frame/v3/security/interceptors/connect"
	"github.com/pitabwire/frame/v3/setup"
	"github.com/pitabwire/util"
)

func main() {
	tmpCtx := context.Background()

	cfg, err := fconfig.LoadWithOIDC[config.RedirectConfig](tmpCtx)
	if err != nil {
		util.Log(tmpCtx).WithError(err).Fatal("could not load config")
		return
	}

	ctx, svc := frame.NewServiceWithContext(tmpCtx,
		frame.WithConfig(&cfg),
		frame.WithDatastore(),
		frame.WithInMemoryCache(handler.CacheName),
	)

	log := util.Log(ctx)
	dbManager := svc.DatastoreManager()
	dbPool := dbManager.GetPool(ctx, datastore.DefaultPoolName)
	if dbPool == nil {
		log.Fatal("database pool is nil")
		return
	}

	// Setup plan: migrate (including the hash of legacy raw IP / user agent)
	// and Trustage schedules. The migration Job must list both steps
	// (`setup migrate workflows`) so the schedules are registered.
	svc.Setup().RegisterFunc(setup.NameMigrate, func(setupCtx context.Context) error {
		migrationPool := dbManager.GetPool(setupCtx, datastore.DefaultMigrationPoolName)
		if migrationPool == nil {
			migrationPool = dbPool
		}
		if migrateErr := dbManager.Migrate(setupCtx, migrationPool, cfg.GetDatabaseMigrationPath(),
			models.Link{}, models.Click{}, models.MaintenanceCursor{}); migrateErr != nil {
			return migrateErr
		}
		hashed, hashErr := repository.NewClickRepository(migrationPool).HashLegacyPII(setupCtx, cfg.ClickHashSalt)
		if hashErr != nil {
			return hashErr
		}
		util.Log(setupCtx).Info("legacy click pii hashed", "rows", hashed)
		return nil
	})
	svc.Setup().RegisterFunc(trustage.StepName, func(setupCtx context.Context) error {
		return trustage.SyncWorkflows(setupCtx, &cfg, "service-redirect", cfg.IsRunSecurely())
	})

	redirectSD := redirectpb.File_redirect_v1_redirect_proto.Services().ByName("RedirectService")
	if frame.ShouldRunSetup(&cfg) {
		svc.Init(ctx, frame.WithPermissionRegistration(redirectSD))
		if setupErr := svc.RunSetupForProcess(ctx, &cfg); setupErr != nil {
			log.WithError(setupErr).Fatal("setup plan failed")
		}
		log.Info("setup plan complete — exiting")
		return
	}

	if err = cfg.ValidateRuntime(); err != nil {
		log.WithError(err).Fatal("redirect runtime configuration is not safe")
		return
	}

	rawCache, ok := svc.GetRawCache(handler.CacheName)
	if !ok {
		log.Fatal("redirect cache not available")
		return
	}

	linkBiz, err := business.NewLinkBusiness(dbPool)
	if err != nil {
		log.WithError(err).Fatal("could not create link business")
		return
	}
	clickOpts := business.ClickOptions{
		Retention:       cfg.ClickRetention,
		BackupRetention: cfg.ClickPIIBackupRetention,
	}
	clickBiz, err := business.NewClickBusiness(dbPool, clickOpts)
	if err != nil {
		log.WithError(err).Fatal("could not create click business")
		return
	}

	// Outbound clients: one timeout per peer class, set at construction.
	analyticsHTTP := frameclient.NewHTTPClient(context.Background(), frameclient.WithHTTPTimeout(10*time.Second))
	probeHTTP := frameclient.NewHTTPClient(context.Background(), frameclient.WithHTTPTimeout(10*time.Second))
	webhookHTTP := frameclient.NewHTTPClient(context.Background(), frameclient.WithHTTPTimeout(10*time.Second))

	analyticsClient := analytics.New(analytics.Config{
		BaseURL:  cfg.AnalyticsBaseURL,
		Org:      cfg.AnalyticsOrg,
		Username: cfg.AnalyticsUsername,
		Password: cfg.AnalyticsPassword,
	}, analyticsHTTP)

	redirectHandler := handler.NewRedirectHandler(
		linkBiz, rawCache, svc.QueueManager(), cfg.QueueClicksName, cfg.ClickHashSalt, cfg.JobsBaseURL,
	)

	clickWorker := &queue.ClickWorker{
		Clicks:     clickBiz,
		Analytics:  analyticsClient,
		Publisher:  svc.QueueManager(),
		ProbeQueue: cfg.QueueProbesName,
	}
	probeWorker := &queue.ProbeWorker{
		Links:           repository.NewLinkRepository(dbPool),
		HTTPClient:      probeHTTP,
		WebhookClient:   webhookHTTP,
		ExpiredWebhooks: cfg.LinkExpiredWebhooks,
		Cache:           rawCache,
		Analytics:       analyticsClient,
	}

	sm := svc.SecurityManager()
	defaultInterceptorList, err := connectinterceptors.DefaultList(ctx, sm.GetAuthenticator(ctx), apierror.ServerInterceptor())
	if err != nil {
		log.WithError(err).Fatal("could not create default interceptors")
		return
	}

	implementation := &handler.RedirectServer{
		DBPool:       dbPool,
		RedirectHd:   redirectHandler,
		ClickOptions: clickOpts,
	}

	server := connect.NewServer(defaultInterceptorList...)
	redirectv1connect.RegisterRedirectServiceHandler(server, implementation)

	mux := http.NewServeMux()
	mux.Handle("/r/", redirectHandler)
	connecthttp.Mount(mux, server)

	svc.Init(ctx,
		frame.WithHTTPHandler(mux),
		frame.WithRegisterPublisher(cfg.QueueClicksName, cfg.QueueClicksURL),
		frame.WithRegisterSubscriber(cfg.QueueClicksName, cfg.QueueClicksURL, clickWorker),
		frame.WithRegisterPublisher(cfg.QueueProbesName, cfg.QueueProbesURL),
		frame.WithRegisterSubscriber(cfg.QueueProbesName, cfg.QueueProbesURL, probeWorker),
	)

	log.Info("redirect service starting")
	if err = svc.Run(ctx, ""); err != nil {
		log.WithError(err).Fatal("could not run server")
	}
}
