package api

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/stretchr/testify/assert"

	"scroll-tech/common/types"
	"scroll-tech/common/types/message"

	"scroll-tech/coordinator/internal/logic/provertask"
	coordinatorType "scroll-tech/coordinator/internal/types"
)

// fakeTask returns a fixed result and records each call.
type fakeTask struct {
	proofType message.ProofType
	task      bool
	err       error
	calls     *[]message.ProofType
}

func (f fakeTask) Assign(*gin.Context, *coordinatorType.GetTaskParameter) (*coordinatorType.GetTaskSchema, error) {
	*f.calls = append(*f.calls, f.proofType)
	if f.err != nil {
		return nil, f.err
	}
	if !f.task {
		return nil, nil
	}
	return &coordinatorType.GetTaskSchema{TaskType: int(f.proofType)}, nil
}

// getTask runs GetTasks for a request body, with the given types holding a task or an error,
// and returns the response and the types it asked, in order.
func getTask(t *testing.T, body string, tasks map[message.ProofType]bool, errs map[message.ProofType]error) (types.Response, []message.ProofType) {
	t.Helper()
	var calls []message.ProofType
	ptc := &GetTaskController{
		proverTasks: map[message.ProofType]provertask.ProverTask{},
		getTaskAccessCounter: promauto.With(prometheus.NewRegistry()).NewCounterVec(prometheus.CounterOpts{
			Name: "test_get_task_access_count",
		}, []string{coordinatorType.LabelProverName, coordinatorType.LabelProverPublicKey, coordinatorType.LabelProverVersion}),
	}
	for _, proofType := range proofTypePriority {
		ptc.proverTasks[proofType] = fakeTask{proofType: proofType, task: tasks[proofType], err: errs[proofType], calls: &calls}
	}

	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest("POST", "/coordinator/v1/get_task", strings.NewReader(body))
	ctx.Request.Header.Set("Content-Type", "application/json")
	ptc.GetTasks(ctx)

	var resp types.Response
	assert.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &resp))
	return resp, calls
}

func taskType(t *testing.T, resp types.Response) int {
	t.Helper()
	data, ok := resp.Data.(map[string]interface{})
	if !assert.True(t, ok, "response data %v", resp.Data) {
		return 0
	}
	return int(data["task_type"].(float64))
}

func TestGetTasksPrefersBundleThenBatchThenChunk(t *testing.T) {
	all := `{"prover_height": 1, "task_types": [1, 2, 3]}`
	every := map[message.ProofType]bool{message.ProofTypeChunk: true, message.ProofTypeBatch: true, message.ProofTypeBundle: true}

	resp, calls := getTask(t, all, every, nil)
	assert.Equal(t, types.Success, resp.ErrCode)
	assert.Equal(t, int(message.ProofTypeBundle), taskType(t, resp))
	assert.Equal(t, []message.ProofType{message.ProofTypeBundle}, calls)

	resp, calls = getTask(t, all, map[message.ProofType]bool{message.ProofTypeChunk: true, message.ProofTypeBatch: true}, nil)
	assert.Equal(t, int(message.ProofTypeBatch), taskType(t, resp))
	assert.Equal(t, []message.ProofType{message.ProofTypeBundle, message.ProofTypeBatch}, calls)

	resp, calls = getTask(t, all, map[message.ProofType]bool{message.ProofTypeChunk: true}, nil)
	assert.Equal(t, int(message.ProofTypeChunk), taskType(t, resp))
	assert.Equal(t, []message.ProofType{message.ProofTypeBundle, message.ProofTypeBatch, message.ProofTypeChunk}, calls)

	// no task types: every type, in the same order
	resp, _ = getTask(t, `{"prover_height": 1}`, every, nil)
	assert.Equal(t, int(message.ProofTypeBundle), taskType(t, resp))
}

func TestGetTasksOnlyAsksRequestedTypes(t *testing.T) {
	every := map[message.ProofType]bool{message.ProofTypeChunk: true, message.ProofTypeBatch: true, message.ProofTypeBundle: true}
	resp, calls := getTask(t, `{"prover_height": 1, "task_types": [1]}`, every, nil)
	assert.Equal(t, int(message.ProofTypeChunk), taskType(t, resp))
	assert.Equal(t, []message.ProofType{message.ProofTypeChunk}, calls)
}

func TestGetTasksEmpty(t *testing.T) {
	resp, calls := getTask(t, `{"prover_height": 1, "task_types": [1, 2, 3]}`, nil, nil)
	assert.Equal(t, types.ErrCoordinatorEmptyProofData, resp.ErrCode)
	assert.Len(t, calls, 3)
}

func TestGetTasksErrorDoesNotHideTaskOfAnotherType(t *testing.T) {
	// a prover that holds an assigned chunk task gets an error from the bundle and batch tasks
	bundleErr := errors.New("prover is already assigned a task")
	batchErr := errors.New("prover is already assigned a dropped batch")
	errs := map[message.ProofType]error{message.ProofTypeBundle: bundleErr, message.ProofTypeBatch: batchErr}
	all := `{"prover_height": 1, "task_types": [1, 2, 3]}`
	resp, _ := getTask(t, all, map[message.ProofType]bool{message.ProofTypeChunk: true}, errs)
	assert.Equal(t, types.Success, resp.ErrCode)
	assert.Equal(t, int(message.ProofTypeChunk), taskType(t, resp))

	// errors and an empty type: empty, so that the proxy can try another coordinator
	resp, calls := getTask(t, all, nil, errs)
	assert.Equal(t, types.ErrCoordinatorEmptyProofData, resp.ErrCode)
	assert.Len(t, calls, 3)

	// every type failed: every error, each with its type, in priority order
	chunkErr := errors.New("internal failure")
	errs[message.ProofTypeChunk] = chunkErr
	resp, _ = getTask(t, all, nil, errs)
	assert.Equal(t, types.ErrCoordinatorGetTaskFailure, resp.ErrCode)
	bundleAt := strings.Index(resp.ErrMsg, message.ProofTypeBundle.String()+": "+bundleErr.Error())
	batchAt := strings.Index(resp.ErrMsg, message.ProofTypeBatch.String()+": "+batchErr.Error())
	chunkAt := strings.Index(resp.ErrMsg, message.ProofTypeChunk.String()+": "+chunkErr.Error())
	assert.True(t, bundleAt >= 0 && batchAt > bundleAt && chunkAt > batchAt, "error message: %q", resp.ErrMsg)
}

func TestGetTasksSingleTypeErrorIsUnlabeled(t *testing.T) {
	blocked := errors.New("check prover task parameter failed, error:public key is blocked")
	resp, _ := getTask(t, `{"prover_height": 1, "task_types": [2]}`, nil, map[message.ProofType]error{message.ProofTypeBatch: blocked})
	assert.Equal(t, types.ErrCoordinatorGetTaskFailure, resp.ErrCode)
	assert.Equal(t, "return prover task err:"+blocked.Error(), resp.ErrMsg)
}

func TestGetTasksStopsAtInternalFailure(t *testing.T) {
	// the bundle preparation failed after its reservation: the poll reserves nothing else
	errs := map[message.ProofType]error{message.ProofTypeBundle: provertask.ErrCoordinatorInternalFailure}
	every := map[message.ProofType]bool{message.ProofTypeBatch: true, message.ProofTypeChunk: true}
	resp, calls := getTask(t, `{"prover_height": 1, "task_types": [1, 2, 3]}`, every, errs)
	assert.Equal(t, types.ErrCoordinatorGetTaskFailure, resp.ErrCode)
	assert.Equal(t, "return prover task err:"+provertask.ErrCoordinatorInternalFailure.Error(), resp.ErrMsg)
	assert.Equal(t, []message.ProofType{message.ProofTypeBundle}, calls)
}

func TestGetTasksRefusesUnknownType(t *testing.T) {
	// 257 and 259 would wrap to chunk and batch as a uint8
	for _, body := range []string{
		`{"prover_height": 1, "task_types": [3, 9]}`,
		`{"prover_height": 1, "task_types": [257]}`,
		`{"prover_height": 1, "task_types": [1, 259]}`,
		`{"prover_height": 1, "task_types": [-1]}`,
	} {
		resp, calls := getTask(t, body, map[message.ProofType]bool{message.ProofTypeChunk: true, message.ProofTypeBundle: true}, nil)
		assert.Equal(t, types.ErrCoordinatorParameterInvalidNo, resp.ErrCode, body)
		assert.Empty(t, calls, body)
	}
}
