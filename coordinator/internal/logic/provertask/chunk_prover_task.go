package provertask

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/scroll-tech/go-ethereum/common"
	"github.com/scroll-tech/go-ethereum/log"
	"github.com/scroll-tech/go-ethereum/params"
	"gorm.io/gorm"

	"scroll-tech/common/types"
	"scroll-tech/common/types/message"
	"scroll-tech/common/utils"

	"scroll-tech/coordinator/internal/config"
	"scroll-tech/coordinator/internal/orm"
	coordinatorType "scroll-tech/coordinator/internal/types"
	cutils "scroll-tech/coordinator/internal/utils"
)

// ChunkProverTask the chunk prover task
type ChunkProverTask struct {
	BaseProverTask

	chunkTaskGetTaskTotal  *prometheus.CounterVec
	chunkTaskGetTaskProver *prometheus.CounterVec
	chunkTaskKeyFailure    prometheus.Counter
}

// NewChunkProverTask new a chunk prover task
func NewChunkProverTask(cfg *config.Config, chainCfg *params.ChainConfig, db *gorm.DB, expectedVk map[string][]byte, reg prometheus.Registerer) *ChunkProverTask {
	cp := &ChunkProverTask{
		BaseProverTask: BaseProverTask{
			db:                 db,
			cfg:                cfg,
			chainCfg:           chainCfg,
			expectedVk:         expectedVk,
			chunkOrm:           orm.NewChunk(db),
			blockOrm:           orm.NewL2Block(db),
			proverTaskOrm:      orm.NewProverTask(db),
			proverBlockListOrm: orm.NewProverBlockList(db),
		},
		chunkTaskGetTaskTotal: promauto.With(reg).NewCounterVec(prometheus.CounterOpts{
			Name: "coordinator_chunk_get_task_total",
			Help: "Total number of chunk get task.",
		}, []string{"fork_name"}),
		chunkTaskGetTaskProver: newGetTaskCounterVec(promauto.With(reg), "chunk"),
		chunkTaskKeyFailure: promauto.With(reg).NewCounter(prometheus.CounterOpts{
			Name: "coordinator_chunk_decryption_key_failure_total",
			Help: "Chunk tasks not assigned because the validium decryption key could not be resolved.",
		}),
	}
	if cfg.L2 != nil && cfg.L2.ValidiumMode {
		keys, err := newDecryptionKeys(cfg)
		if err != nil {
			log.Crit("Cannot start the coordinator in validium mode: a sequencer decryption key is missing or invalid", "err", err)
		}
		cp.decryptionKeys = keys
	}
	return cp
}

// Assign the chunk proof which need to prove
func (cp *ChunkProverTask) Assign(ctx *gin.Context, getTaskParameter *coordinatorType.GetTaskParameter) (*coordinatorType.GetTaskSchema, error) {
	taskCtx, err := cp.checkParameter(ctx)
	if err != nil || taskCtx == nil {
		return nil, fmt.Errorf("check prover task parameter failed, error:%w", err)
	}

	maxActiveAttempts := cp.cfg.ProverManager.ProversPerSession
	maxTotalAttempts := cp.cfg.ProverManager.SessionAttempts
	if taskCtx.ProverProviderType == uint8(coordinatorType.ProverProviderTypeExternal) {
		unassignedChunkCount, getCountError := cp.chunkOrm.GetUnassignedChunkCount(ctx.Copy(), maxActiveAttempts, maxTotalAttempts, getTaskParameter.ProverHeight)
		if getCountError != nil {
			log.Error("failed to get unassigned chunk proving tasks count", "height", getTaskParameter.ProverHeight, "err", getCountError)
			return nil, ErrCoordinatorInternalFailure
		}
		// Assign external prover if unassigned task number exceeds threshold
		if unassignedChunkCount < cp.cfg.ProverManager.ExternalProverThreshold {
			return nil, nil
		}
	}

	var chunkTask *orm.Chunk
	var decryptionKey []byte
	var hardForkName string
	for i := 0; i < 5; i++ {
		var getTaskError error
		var tmpChunkTask *orm.Chunk

		if taskCtx.hasAssignedTask != nil {
			if taskCtx.hasAssignedTask.TaskType != int16(message.ProofTypeChunk) {
				return nil, fmt.Errorf("prover with publicKey %s is already assigned a task. ProverName: %s, ProverVersion: %s", taskCtx.PublicKey, taskCtx.ProverName, taskCtx.ProverVersion)
			}

			log.Debug("retrieved assigned task chunk", "taskID", taskCtx.hasAssignedTask.TaskID, "prover", taskCtx.ProverName)
			tmpChunkTask, getTaskError = cp.chunkOrm.GetChunkByHash(ctx.Copy(), taskCtx.hasAssignedTask.TaskID)
			if getTaskError != nil {
				log.Error("failed to get chunk has assigned to prover", "taskID", taskCtx.hasAssignedTask.TaskID, "err", getTaskError)
				return nil, ErrCoordinatorInternalFailure
			} else if tmpChunkTask == nil {
				// if the assigned chunk dropped, there would be too much issue to assign another
				return nil, fmt.Errorf("prover with publicKey %s is already assigned a dropped chunk. ProverName: %s, ProverVersion: %s",
					taskCtx.PublicKey, taskCtx.ProverName, taskCtx.ProverVersion)
			}
		} else if getTaskParameter.TaskID != "" {
			tmpChunkTask, getTaskError = cp.chunkOrm.GetChunkByHash(ctx.Copy(), getTaskParameter.TaskID)
			if getTaskError != nil {
				log.Error("failed to get expected chunk", "taskID", getTaskParameter.TaskID, "err", getTaskError)
				return nil, ErrCoordinatorInternalFailure
			} else if tmpChunkTask == nil {
				return nil, fmt.Errorf("Expected task (%s) is already dropped", getTaskParameter.TaskID)
			}
		}

		if tmpChunkTask == nil {
			tmpChunkTask, getTaskError = cp.chunkOrm.GetAssignedChunk(ctx.Copy(), maxActiveAttempts, maxTotalAttempts, getTaskParameter.ProverHeight)
			if getTaskError != nil {
				log.Error("failed to get assigned chunk proving tasks", "height", getTaskParameter.ProverHeight, "err", getTaskError)
				return nil, ErrCoordinatorInternalFailure
			}
		}
		// Why here need get again? In order to support a task can assign to multiple prover, need also assign `ProvingTaskAssigned`
		// chunk to prover. But use `proving_status in (1, 2)` will not use the postgres index. So need split the sql.
		if tmpChunkTask == nil {
			tmpChunkTask, getTaskError = cp.chunkOrm.GetUnassignedChunk(ctx.Copy(), maxActiveAttempts, maxTotalAttempts, getTaskParameter.ProverHeight)
			if getTaskError != nil {
				log.Error("failed to get unassigned chunk proving tasks", "height", getTaskParameter.ProverHeight, "err", getTaskError)
				return nil, ErrCoordinatorInternalFailure
			}
		}

		if tmpChunkTask == nil {
			log.Debug("get empty chunk", "height", getTaskParameter.ProverHeight)
			return nil, nil
		}

		taskCtx.taskType = message.ProofTypeChunk
		taskCtx.chunkTask = tmpChunkTask

		var checkErr error
		hardForkName, checkErr = cp.hardForkSanityCheck(ctx, taskCtx)
		if checkErr != nil {
			log.Debug("hard fork sanity check failed", "height", getTaskParameter.ProverHeight, "err", checkErr)
			return nil, nil
		}

		// Resolve the validium decryption key before any attempt is reserved, so that a failed
		// lookup (l2geth down or behind) neither consumes the proving budget nor releases a
		// reservation that this call did not take.
		if getTaskParameter.Universal && cp.decryptionKeys != nil {
			key, keyErr := cp.decryptionKeys.forChunk(ctx.Copy(), tmpChunkTask)
			if keyErr != nil {
				cp.chunkTaskKeyFailure.Inc()
				log.Error("Cannot assign the chunk task: no decryption key for its L1 messages",
					"task_id", tmpChunkTask.Hash, "chunk_index", tmpChunkTask.Index,
					"l1_messages_before", tmpChunkTask.TotalL1MessagesPoppedBefore,
					"l1_messages_in_chunk", tmpChunkTask.TotalL1MessagesPoppedInChunk, "err", keyErr)
				return nil, ErrCoordinatorInternalFailure
			}
			decryptionKey = key
		}

		// we are simply pick the chunk which has been assigned, so don't bother to update attempts or check failed before
		if taskCtx.hasAssignedTask == nil {
			if cp.cfg.ProverManager.SkipFailedProvers {
				// Don't dispatch the same failing job to the same prover
				proverTasks, getFailedTaskError := cp.proverTaskOrm.GetFailedProverTasksByHash(ctx.Copy(), message.ProofTypeChunk, tmpChunkTask.Hash, 2)
				if getFailedTaskError != nil {
					log.Error("failed to get prover tasks", "proof type", message.ProofTypeChunk.String(), "task ID", tmpChunkTask.Hash, "error", getFailedTaskError)
					return nil, ErrCoordinatorInternalFailure
				}
				for i := 0; i < len(proverTasks); i++ {
					if proverTasks[i].ProverPublicKey == taskCtx.PublicKey ||
						taskCtx.ProverProviderType == uint8(coordinatorType.ProverProviderTypeExternal) && cutils.IsExternalProverNameMatch(proverTasks[i].ProverName, taskCtx.ProverName) {
						log.Debug("get empty chunk, the prover already failed this task", "height", getTaskParameter.ProverHeight, "task ID", tmpChunkTask.Hash, "prover name", taskCtx.ProverName, "prover public key", taskCtx.PublicKey)
						return nil, nil
					}
				}
			}

			rowsAffected, updateAttemptsErr := cp.chunkOrm.UpdateChunkAttempts(ctx.Copy(), tmpChunkTask.Index, tmpChunkTask.ActiveAttempts, tmpChunkTask.TotalAttempts)
			if updateAttemptsErr != nil {
				log.Error("failed to update chunk attempts", "height", getTaskParameter.ProverHeight, "err", updateAttemptsErr)
				return nil, ErrCoordinatorInternalFailure
			}

			if rowsAffected == 0 {
				time.Sleep(100 * time.Millisecond)
				continue
			}
		}
		chunkTask = tmpChunkTask
		break
	}

	if chunkTask == nil {
		log.Debug("get empty unassigned chunk after retry 5 times", "height", getTaskParameter.ProverHeight)
		return nil, nil
	}

	log.Info("start chunk generation session", "task_id", chunkTask.Hash, "public key", taskCtx.PublicKey, "prover name", taskCtx.ProverName)
	var proverTask *orm.ProverTask
	if taskCtx.hasAssignedTask == nil {
		proverTask = &orm.ProverTask{
			TaskID:          chunkTask.Hash,
			ProverPublicKey: taskCtx.PublicKey,
			TaskType:        int16(message.ProofTypeChunk),
			ProverName:      taskCtx.ProverName,
			ProverVersion:   taskCtx.ProverVersion,
			ProvingStatus:   int16(types.ProverAssigned),
			FailureType:     int16(types.ProverTaskFailureTypeUndefined),
			// here why need use UTC time. see scroll/common/database/db.go
			AssignedAt: utils.NowUTC(),
		}
	} else {
		proverTask = taskCtx.hasAssignedTask
	}

	taskMsg, err := cp.formatProverTask(ctx.Copy(), proverTask, chunkTask, hardForkName)
	if err != nil {
		cp.recoverActiveAttempts(ctx, chunkTask)
		log.Error("format prover task failure", "task_id", chunkTask.Hash, "err", err)
		return nil, ErrCoordinatorInternalFailure
	}

	if getTaskParameter.Universal {
		var metadata []byte
		taskMsg, metadata, err = cp.applyUniversal(taskMsg, decryptionKey)
		if err != nil {
			cp.recoverActiveAttempts(ctx, chunkTask)
			log.Error("Generate universal prover task failure", "task_id", chunkTask.Hash, "type", "chunk", "err", err)
			return nil, ErrCoordinatorInternalFailure
		}
		proverTask.Metadata = metadata
	}

	if taskCtx.hasAssignedTask == nil {
		if err = cp.proverTaskOrm.InsertProverTask(ctx.Copy(), proverTask); err != nil {
			cp.recoverActiveAttempts(ctx, chunkTask)
			log.Error("insert chunk prover task fail", "task_id", chunkTask.Hash, "publicKey", taskCtx.PublicKey, "err", err)
			return nil, ErrCoordinatorInternalFailure
		}
	}
	// notice uuid is set as a side effect of InsertProverTask
	taskMsg.UUID = proverTask.UUID.String()

	cp.chunkTaskGetTaskTotal.WithLabelValues(hardForkName).Inc()
	cp.chunkTaskGetTaskProver.With(prometheus.Labels{
		coordinatorType.LabelProverName:      proverTask.ProverName,
		coordinatorType.LabelProverPublicKey: proverTask.ProverPublicKey,
		coordinatorType.LabelProverVersion:   proverTask.ProverVersion,
	}).Inc()

	return taskMsg, nil
}

func (cp *ChunkProverTask) formatProverTask(ctx context.Context, task *orm.ProverTask, chunk *orm.Chunk, hardForkName string) (*coordinatorType.GetTaskSchema, error) {
	// Get block hashes.
	blockHashes, dbErr := cp.blockOrm.GetL2BlockHashesByChunkHash(ctx, task.TaskID)
	if dbErr != nil || len(blockHashes) == 0 {
		return nil, fmt.Errorf("failed to fetch block hashes of a chunk, chunk hash:%s err:%v", task.TaskID, dbErr)
	}

	// Get the version byte.
	version, err := cp.version(hardForkName)
	if err != nil {
		return nil, fmt.Errorf("failed to decode version byte: %w", err)
	}

	var taskDetailBytes []byte
	taskDetail := message.ChunkTaskDetail{
		Version:          version,
		BlockHashes:      blockHashes,
		PrevMsgQueueHash: common.HexToHash(chunk.PrevL1MessageQueueHash),
		PostMsgQueueHash: common.HexToHash(chunk.PostL1MessageQueueHash),
		ForkName:         hardForkName,
	}

	taskDetailBytes, err = json.Marshal(taskDetail)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal block hashes hash:%s, err:%w", task.TaskID, err)
	}

	proverTaskSchema := &coordinatorType.GetTaskSchema{
		TaskID:       task.TaskID,
		TaskType:     int(message.ProofTypeChunk),
		TaskData:     string(taskDetailBytes),
		HardForkName: hardForkName,
	}

	log.Debug("TaskData", "task_id", task.TaskID, "task_type", message.ProofTypeChunk.String(), "hard_fork_name", hardForkName, "task_data", proverTaskSchema.TaskData)

	return proverTaskSchema, nil
}

func (cp *ChunkProverTask) recoverActiveAttempts(ctx *gin.Context, chunkTask *orm.Chunk) {
	if err := cp.chunkOrm.DecreaseActiveAttemptsByHash(ctx, chunkTask.Hash); err != nil {
		log.Error("failed to recover chunk active attempts", "hash", chunkTask.Hash, "error", err)
	}
}
