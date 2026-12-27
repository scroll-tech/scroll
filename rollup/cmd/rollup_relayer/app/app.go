package app

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/scroll-tech/da-codec/encoding"
	"github.com/scroll-tech/go-ethereum/core"
	"github.com/scroll-tech/go-ethereum/ethclient"
	"github.com/scroll-tech/go-ethereum/log"
	"github.com/scroll-tech/go-ethereum/rollup/l1"
	"github.com/scroll-tech/go-ethereum/rpc"
	"github.com/urfave/cli/v2"
	"gorm.io/gorm"

	"scroll-tech/common/database"
	"scroll-tech/common/observability"
	"scroll-tech/common/utils"
	"scroll-tech/common/version"

	"scroll-tech/rollup/internal/config"
	"scroll-tech/rollup/internal/controller/relayer"
	"scroll-tech/rollup/internal/controller/watcher"
	"scroll-tech/rollup/internal/orm"
	rutils "scroll-tech/rollup/internal/utils"
)

var app *cli.App

func init() {
	// Set up rollup-relayer app info.
	app = cli.NewApp()
	app.Action = action
	app.Name = "rollup-relayer"
	app.Usage = "The Scroll Rollup Relayer"
	app.Version = version.Version
	app.Flags = append(app.Flags, utils.CommonFlags...)
	app.Flags = append(app.Flags, utils.RollupRelayerFlags...)
	app.Commands = []*cli.Command{}
	app.Before = func(ctx *cli.Context) error {
		return utils.LogSetup(ctx)
	}
	// Register `rollup-relayer-test` app for integration-test.
	utils.RegisterSimulation(app, utils.RollupRelayerApp)
}

func action(ctx *cli.Context) error {
	// Load config file.
	cfgFile := ctx.String(utils.ConfigFileFlag.Name)
	cfg, err := config.NewConfig(cfgFile)
	if err != nil {
		log.Crit("failed to load config file", "config file", cfgFile, "error", err)
	}

	subCtx, cancel := context.WithCancel(ctx.Context)
	// Init db connection
	db, err := database.InitDB(cfg.DBConfig)
	if err != nil {
		log.Crit("failed to init db connection", "err", err)
	}
	defer func() {
		cancel()
		if err = database.CloseDB(db); err != nil {
			log.Crit("failed to close db connection", "error", err)
		}
	}()

	registry := prometheus.DefaultRegisterer
	observability.Server(ctx, db)

	// Init l2geth connection
	l2client, err := rpc.Dial(cfg.L2Config.Endpoint)
	if err != nil {
		log.Crit("failed to connect l2 geth", "config file", cfgFile, "error", err)
	}
	l2ethClient := ethclient.NewClient(l2client)

	genesisPath := ctx.String(utils.Genesis.Name)
	genesis, err := utils.ReadGenesis(genesisPath)
	if err != nil {
		log.Crit("failed to read genesis", "genesis file", genesisPath, "error", err)
	}

	// sanity check config
	if cfg.L2Config.RelayerConfig.BatchSubmission == nil {
		log.Crit("cfg.L2Config.RelayerConfig.BatchSubmission must not be nil")
	}
	if cfg.L2Config.RelayerConfig.BatchSubmission.MinBatches < 1 {
		log.Crit("cfg.L2Config.RelayerConfig.SenderConfig.BatchSubmission.MinBatches must be at least 1")
	}
	if cfg.L2Config.RelayerConfig.BatchSubmission.MaxBatches < 1 {
		log.Crit("cfg.L2Config.RelayerConfig.SenderConfig.BatchSubmission.MaxBatches must be at least 1")
	}
	if cfg.L2Config.BatchProposerConfig.MaxChunksPerBatch <= 0 {
		log.Crit("cfg.L2Config.BatchProposerConfig.MaxChunksPerBatch must be greater than 0")
	}
	if cfg.L2Config.ChunkProposerConfig.MaxL2GasPerChunk <= 0 {
		log.Crit("cfg.L2Config.ChunkProposerConfig.MaxL2GasPerChunk must be greater than 0")
	}
	if cfg.L2Config.RelayerConfig.SenderConfig.FusakaTimestamp == 0 {
		log.Crit("cfg.L2Config.RelayerConfig.SenderConfig.FusakaTimestamp must be set")
	}

	l2relayer, err := relayer.NewLayer2Relayer(ctx.Context, l2ethClient, db, cfg.L2Config.RelayerConfig, genesis.Config, relayer.ServiceTypeL2RollupRelayer, registry)
	if err != nil {
		log.Crit("failed to create l2 relayer", "config file", cfgFile, "error", err)
	}

	minCodecVersion := encoding.CodecVersion(ctx.Uint(utils.MinCodecVersionFlag.Name))
	if minCodecVersion < encoding.CodecV7 {
		log.Crit("min codec version must be greater than or equal to CodecV7", "minCodecVersion", minCodecVersion)
	}
	if cfg.L2Config.RelayerConfig.ValidiumMode && minCodecVersion < encoding.CodecV10 {
		log.Crit("min codec version must be greater than or equal to CodecV10 in validium mode", "minCodecVersion", minCodecVersion)
	}

	chunkProposer := watcher.NewChunkProposer(subCtx, cfg.L2Config.ChunkProposerConfig, minCodecVersion, genesis.Config, db, registry)
	batchProposer := watcher.NewBatchProposer(subCtx, cfg.L2Config.BatchProposerConfig, minCodecVersion, genesis.Config, db, cfg.L2Config.RelayerConfig.ValidiumMode, registry)
	bundleProposer := watcher.NewBundleProposer(subCtx, cfg.L2Config.BundleProposerConfig, minCodecVersion, genesis.Config, db, registry)

	if cfg.L2Config.RelayerConfig.ValidiumMode {
		if err = watcher.CheckLastRollupCut(subCtx, db, cfg.L2Config.LastRollupBlock); err != nil {
			log.Crit("validium mode cannot start", "error", err)
		}
		if err = watcher.CheckRollupBatchesCommitted(subCtx, db); err != nil {
			log.Crit("validium mode cannot start", "error", err)
		}
		rotations := watcher.NewKeyRotations(l2client)
		// Commit no validium batch before the contract upgrade is final on L1.
		if err = watcher.WaitForEncryptionKey(subCtx, rotations, 10*time.Second); err != nil {
			log.Crit("failed to wait for the first encryption key", "error", err)
		}
		chunkProposer.SetKeyRotations(rotations)
		batchProposer.SetKeyRotations(rotations)
		bundleProposer.SetKeyRotations(rotations)
	} else {
		if err = checkRollupContract(subCtx, cfg); err != nil {
			log.Crit("rollup mode cannot start", "error", err)
		}
	}
	if last := cfg.L2Config.LastRollupBlock; last != 0 && !cfg.L2Config.RelayerConfig.ValidiumMode {
		if err = checkLastRollupBlock(subCtx, cfg, genesis, db, l2client, last); err != nil {
			log.Crit("last_rollup_block is not valid", "last_rollup_block", last, "error", err)
		}
		log.Info("Rollup mode stops at the last rollup block", "last_rollup_block", last)
		chunkProposer.SetLastRollupBlock(last)
		batchProposer.SetLastRollupBlock(last)
		bundleProposer.SetLastRollupBlock(last)
	}

	l2watcher := watcher.NewL2WatcherClient(subCtx, l2client, cfg.L2Config.Confirmations, cfg.L2Config.L2MessageQueueAddress, cfg.L2Config.WithdrawTrieRootSlot, genesis.Config, db, cfg.L2Config.RelayerConfig.ValidiumMode, registry)

	if cfg.RecoveryConfig != nil && cfg.RecoveryConfig.Enable {
		log.Info("Starting rollup-relayer in recovery mode", "version", version.Version)

		l1Client, err := ethclient.Dial(cfg.L1Config.Endpoint)
		if err != nil {
			return fmt.Errorf("failed to connect to L1 client: %w", err)
		}
		reader, err := l1.NewReader(context.Background(), l1.Config{
			ScrollChainAddress:    genesis.Config.Scroll.L1Config.ScrollChainAddress,
			L1MessageQueueAddress: genesis.Config.Scroll.L1Config.L1MessageQueueAddress,
		}, l1Client)
		if err != nil {
			return fmt.Errorf("failed to create L1 reader: %w", err)
		}

		fullRecovery, err := relayer.NewFullRecovery(subCtx, cfg, genesis, db, chunkProposer, batchProposer, bundleProposer, l2watcher, l1Client, reader)
		if err != nil {
			return fmt.Errorf("failed to create full recovery: %w", err)
		}
		if err = fullRecovery.RestoreFullPreviousState(); err != nil {
			log.Crit("failed to restore full previous state", "error", err)
		}

		return nil
	}

	// Watcher loop to fetch missing blocks
	if cfg.L2Config.DisableL2Watcher {
		log.Info("L2 watcher is disabled (disable_l2_watcher=true), skipping missing-blocks fetch loop")
	} else {
		go utils.LoopWithContext(subCtx, 2*time.Second, func(ctx context.Context) {
			number, loopErr := rutils.GetLatestConfirmedBlockNumber(ctx, l2ethClient, cfg.L2Config.Confirmations)
			if loopErr != nil {
				log.Error("failed to get block number", "err", loopErr)
				return
			}
			// errors are logged in the try method as well
			_ = l2watcher.TryFetchRunningMissingBlocks(number)
		})
	}

	go utils.Loop(subCtx, time.Duration(cfg.L2Config.ChunkProposerConfig.ProposeIntervalMilliseconds)*time.Millisecond, chunkProposer.TryProposeChunk)

	go utils.Loop(subCtx, time.Duration(cfg.L2Config.BatchProposerConfig.ProposeIntervalMilliseconds)*time.Millisecond, batchProposer.TryProposeBatch)

	go utils.Loop(subCtx, 10*time.Second, bundleProposer.TryProposeBundle)

	go utils.Loop(subCtx, 2*time.Second, l2relayer.ProcessPendingBatches)

	go utils.Loop(subCtx, 15*time.Second, l2relayer.ProcessPendingBundles)

	// Finish start all rollup relayer functions.
	log.Info("Start rollup-relayer successfully", "version", version.Version)

	// Catch CTRL-C to ensure a graceful shutdown.
	interrupt := make(chan os.Signal, 1)
	signal.Notify(interrupt, os.Interrupt)

	// Wait until the interrupt signal is received from an OS signal.
	<-interrupt

	return nil
}

// Run rollup relayer cmd instance.
func Run() {
	if err := app.Run(os.Args); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// checkLastRollupBlock checks block last before the rollup-mode relayer stops at it: the L1 queue
// is paused, L2 includes every queued message at or before it, and no chunk extends past it.
func checkLastRollupBlock(ctx context.Context, cfg *config.Config, genesis *core.Genesis, db *gorm.DB, l2client *rpc.Client, last uint64) error {
	ctx, cancel := context.WithTimeout(ctx, startupCheckTimeout)
	defer cancel()
	if genesis.Config.Scroll.L1Config == nil {
		return fmt.Errorf("the genesis has no scroll.l1Config: the L1 message queue address is unknown")
	}
	l1Client, err := ethclient.DialContext(ctx, cfg.L2Config.RelayerConfig.SenderConfig.Endpoint)
	if err != nil {
		return fmt.Errorf("failed to connect to L1: %w", err)
	}
	defer l1Client.Close()
	queue := genesis.Config.Scroll.L1Config.L1MessageQueueV2Address
	if err := watcher.CheckLastRollupBlock(ctx, l1Client, l2client, queue, last); err != nil {
		return err
	}
	unchunked, err := orm.NewChunk(db).GetUnchunkedBlockHeight(ctx)
	if err != nil {
		return fmt.Errorf("failed to read the chunk height: %w", err)
	}
	if unchunked > last+1 {
		return fmt.Errorf("blocks up to %d are already in chunks, past the last rollup block", unchunked-1)
	}
	return nil
}

// startupCheckTimeout bounds each startup check: the RPC client has no HTTP timeout, and the
// startup context has no deadline.
const startupCheckTimeout = 30 * time.Second

// checkRollupContract refuses rollup mode once the L1 contract is the validium contract, for
// example a rollup-mode restart after operation 2 by mistake. It checks the address that the
// relayer sends commits to.
func checkRollupContract(ctx context.Context, cfg *config.Config) error {
	ctx, cancel := context.WithTimeout(ctx, startupCheckTimeout)
	defer cancel()
	l1Client, err := ethclient.DialContext(ctx, cfg.L2Config.RelayerConfig.SenderConfig.Endpoint)
	if err != nil {
		return fmt.Errorf("failed to connect to L1: %w", err)
	}
	defer l1Client.Close()
	migrated, err := watcher.RollupContractMigrated(ctx, l1Client, cfg.L2Config.RelayerConfig.RollupContractAddress)
	if err != nil {
		return err
	}
	if migrated {
		return fmt.Errorf("ScrollChain is already the validium contract: set validium_mode and restart")
	}
	return nil
}
