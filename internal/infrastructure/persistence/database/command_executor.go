package database

import (
	"context"
	"database/sql"

	"github.com/domainry/domainry-delivery/internal/application"
	"github.com/domainry/domainry-delivery/internal/monitoringmodel"
	"github.com/domainry/domainry-delivery/internal/utcjson"
)

// commandTarget is the persistence identity used by the shared Foundation
// operation ledger. It is deliberately aggregate-neutral: Product,
// DeliveryRun, and cross-aggregate lifecycle repositories all execute through
// the same transaction/receipt boundary.
type commandTarget struct {
	workspaceID   string
	resourceType  string
	resourceID    string
	operationKind string
}

// executeCommand owns the mechanics shared by every strong Delivery write:
// begin one transaction, claim or replay the immutable operation receipt,
// execute the aggregate-specific commit, persist the exact terminal result,
// and commit. Aggregate repositories supply only the work performed inside
// that boundary.
func executeCommand[T any](
	ctx context.Context,
	store *Store,
	target commandTarget,
	mutation application.Mutation,
	commit func(*sql.Tx) (T, error),
) (result T, resultErr error) {
	var zero T
	identity := operationID(target.workspaceID, target.resourceType, target.resourceID, target.operationKind, mutation.ClientID)
	ctx, span := monitoringmodel.StartDeliveryCommandSpan(ctx, identity)
	outcome := "error"
	defer func() { monitoringmodel.FinishDeliveryCommandSpan(span, outcome, resultErr) }()

	transaction, err := store.db.BeginTx(ctx, &sql.TxOptions{})
	if err != nil {
		return zero, storageError(err)
	}
	defer func() { _ = transaction.Rollback() }()

	receipt, replay, err := store.claimOperation(
		ctx,
		transaction,
		target.workspaceID,
		target.resourceType,
		target.resourceID,
		target.operationKind,
		identity,
		mutation,
	)
	if err != nil {
		return zero, err
	}
	if replay {
		var saved T
		if err := utcjson.Unmarshal(receipt.Result, &saved); err != nil {
			return zero, storageError(err)
		}
		if err := transaction.Commit(); err != nil {
			return zero, storageError(err)
		}
		outcome = "replayed"
		return saved, nil
	}

	result, err = commit(transaction)
	if err != nil {
		return zero, err
	}
	resultJSON, err := utcjson.Marshal(result)
	if err != nil {
		return zero, storageError(err)
	}
	if err := store.completeOperation(ctx, transaction, receipt, resultJSON, mutation.OccurredAt); err != nil {
		return zero, err
	}
	if err := transaction.Commit(); err != nil {
		return zero, storageError(err)
	}
	outcome = "committed"
	return result, nil
}
