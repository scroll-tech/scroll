package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/scroll-tech/go-ethereum/common"
	"github.com/scroll-tech/go-ethereum/common/hexutil"
	"github.com/scroll-tech/go-ethereum/core/types"
	"github.com/scroll-tech/go-ethereum/ethclient"
	"github.com/urfave/cli/v2"
	"gorm.io/gorm"

	"scroll-tech/common/database"
	cutils "scroll-tech/common/utils"

	backendabi "scroll-tech/bridge-history-api/abi"
	"scroll-tech/bridge-history-api/internal/config"
	"scroll-tech/bridge-history-api/internal/orm"
	btypes "scroll-tech/bridge-history-api/internal/types"
	"scroll-tech/bridge-history-api/internal/utils"
)

const (
	scrollMainnetChainID = 534352
	mainnetSCRGateway    = "0x49571d73E6e7698cbEF0b2283277bc18BbFad703"
	mainnetL1SCR         = "0xD26426393d9ccE416D36b3310F6D02eefF2796fB"
	mainnetL2SCR         = "0xd29687c813D741E2F938F4aC377128810E217b1b"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	app := &cli.App{
		Name:  "backfill-scr",
		Usage: "Repair Scroll mainnet SCR withdrawals indexed as zero-value ETH",
		Flags: []cli.Flag{
			&cutils.ConfigFileFlag,
			&cli.StringFlag{Name: "tx-hash", Usage: "Only inspect this L2 transaction hash"},
			&cli.BoolFlag{Name: "apply", Usage: "Write verified repairs to the database. The default is a read-only preview."},
		},
		Action: backfill,
	}
	if err := app.RunContext(ctx, os.Args); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func backfill(c *cli.Context) error {
	var onlyTxHash string
	if input := c.String("tx-hash"); input != "" {
		decoded, err := hexutil.Decode(input)
		if err != nil || len(decoded) != common.HashLength {
			return fmt.Errorf("invalid L2 transaction hash %q", input)
		}
		onlyTxHash = common.BytesToHash(decoded).Hex()
	}

	cfg, err := config.NewConfig(c.String(cutils.ConfigFileFlag.Name))
	if err != nil {
		return fmt.Errorf("load bridge history config: %w", err)
	}
	if cfg.L2 == nil || cfg.L2.Endpoint == "" || cfg.DB == nil {
		return fmt.Errorf("bridge history config must include the L2 endpoint and database")
	}
	gatewayAddr := cfg.L2.SCRGatewayAddr
	if gatewayAddr == "" {
		gatewayAddr = mainnetSCRGateway
	}
	if !common.IsHexAddress(gatewayAddr) || common.HexToAddress(gatewayAddr) == (common.Address{}) {
		return fmt.Errorf("invalid L2.SCRGatewayAddr")
	}
	if !common.IsHexAddress(cfg.L2.MessengerAddr) || common.HexToAddress(cfg.L2.MessengerAddr) == (common.Address{}) {
		return fmt.Errorf("invalid L2.MessengerAddr")
	}
	gateway := common.HexToAddress(gatewayAddr)
	messenger := common.HexToAddress(cfg.L2.MessengerAddr)

	ctx := c.Context
	rpcCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	client, err := ethclient.DialContext(rpcCtx, cfg.L2.Endpoint)
	if err != nil {
		return fmt.Errorf("connect to Scroll L2 RPC: %w", err)
	}
	defer client.Close()
	chainID, err := client.ChainID(rpcCtx)
	if err != nil {
		return fmt.Errorf("read L2 chain ID: %w", err)
	}
	if !chainID.IsUint64() || chainID.Uint64() != scrollMainnetChainID {
		return fmt.Errorf("expected Scroll mainnet chain ID %d, got %s", scrollMainnetChainID, chainID)
	}

	db, err := database.InitDB(cfg.DB)
	if err != nil {
		return fmt.Errorf("connect to bridge history database: %w", err)
	}
	defer func() { _ = database.CloseDB(db) }()

	var repairs []orm.CrossMessage
	query := missedWithdrawals(db.WithContext(ctx), gateway)
	if onlyTxHash != "" {
		query = query.Where("l2_tx_hash = ?", onlyTxHash)
	}
	if err := query.Select("id", "message_hash", "l2_tx_hash", "l2_block_number").Order("id").Find(&repairs).Error; err != nil {
		return fmt.Errorf("find missed SCR withdrawals: %w", err)
	}
	for i := range repairs {
		row := &repairs[i]
		event, err := recoverWithdrawal(ctx, client, gateway, messenger, row)
		if err != nil {
			return fmt.Errorf("recover message %s in L2 transaction %s: %w", row.MessageHash, row.L2TxHash, err)
		}
		row.Sender = event.From.Hex()
		row.Receiver = event.To.Hex()
		row.L1TokenAddress = event.L1Token.Hex()
		row.L2TokenAddress = event.L2Token.Hex()
		row.TokenAmounts = event.Amount.String()
		_, _ = fmt.Fprintf(c.App.Writer, "tx=%s message=%s sender=%s receiver=%s amount_wei=%s\n", row.L2TxHash, row.MessageHash, row.Sender, row.Receiver, row.TokenAmounts)
	}
	if !c.Bool("apply") {
		_, _ = fmt.Fprintf(c.App.Writer, "Dry run: %d verified SCR withdrawals\n", len(repairs))
		return nil
	}

	var updated int64
	err = db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, row := range repairs {
			result := missedWithdrawals(tx, gateway).
				Where("id = ? AND message_hash = ? AND l2_tx_hash = ? AND l2_block_number = ?", row.ID, row.MessageHash, row.L2TxHash, row.L2BlockNumber).
				Updates(map[string]any{
					"sender":           row.Sender,
					"receiver":         row.Receiver,
					"token_type":       btypes.TokenTypeERC20,
					"l1_token_address": row.L1TokenAddress,
					"l2_token_address": row.L2TokenAddress,
					"token_amounts":    row.TokenAmounts,
				})
			if result.Error != nil {
				return fmt.Errorf("update SCR withdrawal %s: %w", row.MessageHash, result.Error)
			}
			updated += result.RowsAffected
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("apply SCR withdrawal backfill: %w", err)
	}
	_, _ = fmt.Fprintf(c.App.Writer, "Updated %d SCR withdrawals (%d no longer matched)\n", updated, int64(len(repairs))-updated)
	return nil
}

func missedWithdrawals(db *gorm.DB, gateway common.Address) *gorm.DB {
	return db.Model(&orm.CrossMessage{}).
		Where("message_type = ? AND sender = ? AND message_from = ? AND token_type = ? AND token_amounts = ?",
			btypes.MessageTypeL2SentMessage, gateway.Hex(), gateway.Hex(), btypes.TokenTypeETH, "0").
		Where("message_hash IS NOT NULL AND l2_tx_hash IS NOT NULL AND deleted_at IS NULL")
}

func recoverWithdrawal(ctx context.Context, client *ethclient.Client, gateway, messenger common.Address, row *orm.CrossMessage) (*backendabi.ERC20MessageEvent, error) {
	rpcCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	txHash := common.HexToHash(row.L2TxHash)
	receipt, err := client.TransactionReceipt(rpcCtx, txHash)
	if err != nil {
		return nil, fmt.Errorf("read L2 receipt: %w", err)
	}
	if receipt.TxHash != txHash || receipt.Status != types.ReceiptStatusSuccessful || receipt.BlockNumber == nil || receipt.BlockNumber.Uint64() != row.L2BlockNumber {
		return nil, fmt.Errorf("receipt does not match the indexed L2 transaction and block")
	}

	messageHash := common.HexToHash(row.MessageHash)
	var sentMessage *backendabi.L2SentMessageEvent
	for _, entry := range receipt.Logs {
		if entry == nil || entry.Removed || len(entry.Topics) == 0 {
			continue
		}
		switch {
		case entry.Address == messenger && entry.Topics[0] == backendabi.L2SentMessageEventSig:
			var sent backendabi.L2SentMessageEvent
			if err := utils.UnpackLog(backendabi.IL2ScrollMessengerABI, &sent, "SentMessage", *entry); err != nil {
				return nil, fmt.Errorf("decode SentMessage log %d: %w", entry.Index, err)
			}
			if sent.Sender != gateway {
				continue
			}
			if sentMessage != nil {
				return nil, fmt.Errorf("found another SCR SentMessage before its WithdrawERC20 event")
			}
			if sent.Value != nil && sent.MessageNonce != nil && utils.ComputeMessageHash(sent.Sender, sent.Target, sent.Value, sent.MessageNonce, sent.Message) == messageHash {
				sentMessage = &sent
			}
		case sentMessage != nil && entry.Address == gateway && entry.Topics[0] == backendabi.L2WithdrawERC20Sig:
			var event backendabi.ERC20MessageEvent
			if err := utils.UnpackLog(backendabi.IL2ERC20GatewayABI, &event, "WithdrawERC20", *entry); err != nil {
				return nil, fmt.Errorf("decode WithdrawERC20 log %d: %w", entry.Index, err)
			}
			if event.L1Token != common.HexToAddress(mainnetL1SCR) || event.L2Token != common.HexToAddress(mainnetL2SCR) || event.Amount == nil {
				return nil, fmt.Errorf("WithdrawERC20 log %d is not an SCR withdrawal", entry.Index)
			}
			payload, err := backendabi.IL1ERC20GatewayABI.Pack("finalizeWithdrawERC20", event.L1Token, event.L2Token, event.From, event.To, event.Amount, event.Data)
			if err != nil {
				return nil, fmt.Errorf("encode SCR withdrawal calldata: %w", err)
			}
			if !bytes.Equal(payload, sentMessage.Message) {
				return nil, fmt.Errorf("WithdrawERC20 log %d does not match the indexed SentMessage", entry.Index)
			}
			return &event, nil
		}
	}
	return nil, fmt.Errorf("no matching SentMessage and WithdrawERC20 logs in the receipt")
}
