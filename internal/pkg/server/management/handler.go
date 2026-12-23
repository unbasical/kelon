package management

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/open-policy-agent/opa/v1/ast"
	"github.com/open-policy-agent/opa/v1/bundle"
	"github.com/open-policy-agent/opa/v1/plugins"
	"github.com/open-policy-agent/opa/v1/server/types"
	"github.com/open-policy-agent/opa/v1/server/writer"
	"github.com/open-policy-agent/opa/v1/storage"
	"github.com/open-policy-agent/opa/v1/util"
	"github.com/pkg/errors"
	"github.com/unbasical/kelon/internal/pkg/constants"
	"github.com/unbasical/kelon/internal/pkg/constants/logging"
	"github.com/unbasical/kelon/internal/pkg/server"
)

type patchImpl struct {
	path  storage.Path
	op    storage.PatchOp
	value any
}

/*
 * ================ Data API ================
 */

// Migration from github.com/open-policy-agent/opa/server/server.go
func (s *managementServer) handleV1DataPut(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	engine := (*s.config.Compiler).GetEngine()

	// Parse input
	var value any
	if err := util.NewJSONDecoder(r.Body).Decode(&value); err != nil {
		server.WriteError(w, http.StatusBadRequest, types.CodeInvalidParameter, err)
		return
	}

	// Prepare transaction
	path, txn, err := s.preparePathCheckedTransaction(ctx, r.URL.Path, engine, w)
	if err != nil {
		return
	}
	// Read from store and check if data already exists
	_, err = engine.Store.Read(ctx, txn, path)
	if err != nil {
		if !storage.IsNotFound(err) {
			s.abortWithInternalServerError(ctx, engine, txn, w, err)
			return
		}
		if err := storage.MakeDir(ctx, engine.Store, txn, path[:len(path)-1]); err != nil {
			s.abortWithInternalServerError(ctx, engine, txn, w, err)
			return
		}
	} else if r.Header.Get("If-None-Match") == "*" {
		engine.Store.Abort(ctx, txn)
		logging.LogForComponent("managementServer").Infof("Update data with If-None-Match header at path: %s", path.String())
		w.WriteHeader(http.StatusNotModified)
		return
	}

	// Write to storage
	if err := engine.Store.Write(ctx, txn, storage.AddOp, path, value); err != nil {
		s.abortWithInternalServerError(ctx, engine, txn, w, err)
		return
	}

	s.checkPathConflictsCommitAndRespond(ctx, txn, engine, w, path)
}

// Migration from github.com/open-policy-agent/opa/server/server.go
func (s *managementServer) handleV1DataPatch(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	engine := (*s.config.Compiler).GetEngine()

	// Parse Path
	path, ok := storage.ParsePathEscaped("/" + strings.Trim(r.URL.Path, "/"))
	if !ok {
		writeBadPath(w, r.URL.Path)
		return
	}

	// Parse input
	var ops []types.PatchV1
	if err := util.NewJSONDecoder(r.Body).Decode(&ops); err != nil {
		server.WriteError(w, http.StatusBadRequest, types.CodeInvalidParameter, err)
		return
	}

	patches, err := s.prepareV1PatchSlice(path.String(), ops)
	if err != nil {
		server.WriteError(w, http.StatusBadRequest, types.CodeInternal, err)
		return
	}

	// Start transaction
	txn, err := engine.Store.NewTransaction(ctx, storage.WriteParams)
	if err != nil {
		server.WriteError(w, http.StatusBadRequest, types.CodeInternal, err)
		return
	}

	// Write patches
	for _, patch := range patches {
		// Check path scope before start
		if err := s.checkPathScope(ctx, txn, path); err != nil {
			s.abortWithInternalServerError(ctx, engine, txn, w, err)
			return
		}

		// Write one patch
		if err := engine.Store.Write(ctx, txn, patch.op, patch.path, patch.value); err != nil {
			s.abortWithInternalServerError(ctx, engine, txn, w, err)
			return
		}
	}

	s.checkPathConflictsCommitAndRespond(ctx, txn, engine, w, path)
}

// Migration from github.com/open-policy-agent/opa/server/server.go
func (s *managementServer) handleV1DataDelete(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	engine := (*s.config.Compiler).GetEngine()

	// Prepare transaction
	path, txn, err := s.preparePathCheckedTransaction(ctx, r.URL.Path, engine, w)
	if err != nil {
		return
	}
	_, err = engine.Store.Read(ctx, txn, path)
	if err != nil {
		s.abortWithInternalServerError(ctx, engine, txn, w, err)
		return
	}

	// Write to storage
	if err := engine.Store.Write(ctx, txn, storage.RemoveOp, path, nil); err != nil {
		s.abortWithInternalServerError(ctx, engine, txn, w, err)
		return
	}

	// Commit the transaction
	if err := engine.Store.Commit(ctx, txn); err != nil {
		s.abortWithInternalServerError(ctx, engine, txn, w, err)
		return
	}

	// Writes result
	logging.LogForComponent("managementServer").Infof("Deleted Data at path: %s", path.String())
	w.WriteHeader(http.StatusNoContent)
}

/*
 * ================ Policy API ================
 */

// Migration from github.com/open-policy-agent/opa/server/server.go
func (s *managementServer) handleV1PolicyGet(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	engine := (*s.config.Compiler).GetEngine()

	// Parse Path
	path, ok := storage.ParsePathEscaped("/" + strings.Trim(r.PathValue(constants.URLParamID), "/"))
	if !ok {
		writeBadPath(w, r.URL.Path)
		return
	}

	txn, err := engine.Store.NewTransaction(ctx)
	if err != nil {
		s.abortWithInternalServerError(ctx, engine, txn, w, err)
		return
	}
	defer engine.Store.Abort(ctx, txn)

	id := strings.TrimPrefix(path.String(), "/")
	logging.LogForComponent("managementServer").Debugf("Listing policies for %s", id)
	bs, err := engine.Store.GetPolicy(ctx, txn, id)
	if err != nil {
		s.abortWithInternalServerError(ctx, engine, txn, w, err)
		return
	}

	compiler := engine.GetCompiler()
	resp := types.PolicyGetResponseV1{
		Result: types.PolicyV1{
			ID:  id,
			Raw: string(bs),
			AST: compiler.Modules[id],
		},
	}

	server.WriteJSON(w, http.StatusOK, resp)
}

// Migration from github.com/open-policy-agent/opa/server/server.go
func (s *managementServer) handleV1PolicyGetList(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	engine := (*s.config.Compiler).GetEngine()

	txn, err := engine.Store.NewTransaction(ctx)
	if err != nil {
		s.abortWithInternalServerError(ctx, engine, txn, w, err)
		return
	}
	defer engine.Store.Abort(ctx, txn)

	var policies []types.PolicyV1
	compiler := engine.GetCompiler()

	// Only return policies from the store, the compiler
	ids, err := engine.Store.ListPolicies(ctx, txn)
	if err != nil {
		s.abortWithInternalServerError(ctx, engine, txn, w, err)
		return
	}
	for _, id := range ids {
		bs, err := engine.Store.GetPolicy(ctx, txn, id)
		logging.LogForComponent("managementServer").Debugf("Listing policies for %s", id)
		if err != nil {
			s.abortWithInternalServerError(ctx, engine, txn, w, err)
			return
		}
		policy := types.PolicyV1{
			ID:  id,
			Raw: string(bs),
			AST: compiler.Modules[id],
		}
		policies = append(policies, policy)
	}

	server.WriteJSON(w, http.StatusOK, types.PolicyListResponseV1{Result: policies})
}

// Migration from github.com/open-policy-agent/opa/server/server.go
func (s *managementServer) handleV1PolicyPut(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	engine := (*s.config.Compiler).GetEngine()

	// Read request body
	buf, err := io.ReadAll(r.Body)
	if err != nil {
		server.WriteError(w, http.StatusBadRequest, types.CodeInvalidParameter, err)
		return
	}

	// Parse Path
	path, ok := storage.ParsePathEscaped("/" + strings.Trim(r.PathValue(constants.URLParamID), "/"))
	if !ok {
		writeBadPath(w, r.URL.Path)
		return
	}

	// Start transaction
	txn, err := engine.Store.NewTransaction(ctx, storage.WriteParams)
	if err != nil {
		server.WriteError(w, http.StatusBadRequest, types.CodeInternal, err)
		return
	}

	// Parse module
	id := strings.TrimPrefix(path.String(), "/")
	parsedMod, err := ast.ParseModule(id, string(buf))
	if err != nil {
		s.abortWithBadRequest(ctx, engine, txn, w, err)
		return
	}
	if parsedMod == nil {
		s.abortWithBadRequest(ctx, engine, txn, w, errors.Errorf("empty module"))
		return
	}

	if err = s.checkPolicyPackageScope(ctx, txn, parsedMod.Package); err != nil {
		s.abortWithInternalServerError(ctx, engine, txn, w, err)
		return
	}

	// Load all modules and add parsed module
	modules, err := s.loadModules(ctx, txn)
	if err != nil {
		s.abortWithInternalServerError(ctx, engine, txn, w, err)
		return
	}
	modules[id] = parsedMod

	// Compile module in combination with other modules
	c := ast.NewCompiler().SetErrorLimit(1).WithPathConflictsCheck(storage.NonEmpty(ctx, engine.Store, txn))
	c.Compile(modules)
	if c.Failed() {
		s.abortWithBadRequest(ctx, engine, txn, w, c.Errors)
		return
	}

	// Upsert policy
	if err := engine.Store.UpsertPolicy(ctx, txn, id, buf); err != nil {
		s.abortWithInternalServerError(ctx, engine, txn, w, err)
		return
	}

	// Commit the transaction
	if err := engine.Store.Commit(ctx, txn); err != nil {
		s.abortWithInternalServerError(ctx, engine, txn, w, err)
		return
	}

	// Writes result
	logging.LogForComponent("managementServer").Infof("Updated Policy at path: %s", id)
	server.WriteJSON(w, http.StatusOK, make(map[string]string))
}

// Migration from github.com/open-policy-agent/opa/server/server.go
func (s *managementServer) handleV1PolicyDelete(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	engine := (*s.config.Compiler).GetEngine()

	// Parse Path
	path, ok := storage.ParsePathEscaped("/" + strings.Trim(r.PathValue(constants.URLParamID), "/"))
	if !ok {
		writeBadPath(w, r.URL.Path)
		return
	}

	// Start transaction
	txn, err := engine.Store.NewTransaction(ctx, storage.WriteParams)
	if err != nil {
		server.WriteError(w, http.StatusBadRequest, types.CodeInternal, err)
		return
	}

	// Check policy scope
	id := strings.TrimPrefix(path.String(), "/")
	if err = s.checkPolicyIDScope(ctx, txn, id); err != nil {
		s.abortWithInternalServerError(ctx, engine, txn, w, err)
		return
	}

	// Load all modules and remove module to delete
	modules, err := s.loadModules(ctx, txn)
	if err != nil {
		s.abortWithInternalServerError(ctx, engine, txn, w, err)
		return
	}
	delete(modules, id)

	// Compile module in combination with other modules
	c := ast.NewCompiler().SetErrorLimit(1)
	c.Compile(modules)
	if c.Failed() {
		s.abortWithBadRequest(ctx, engine, txn, w, err)
		return
	}

	// Delete policy
	if err := engine.Store.DeletePolicy(ctx, txn, id); err != nil {
		s.abortWithInternalServerError(ctx, engine, txn, w, err)
		return
	}

	// Commit the transaction
	if err := engine.Store.Commit(ctx, txn); err != nil {
		s.abortWithInternalServerError(ctx, engine, txn, w, err)
		return
	}

	// Writes result
	logging.LogForComponent("managementServer").Infof("Deleted Policy at path: %s", id)
	server.WriteJSON(w, http.StatusOK, make(map[string]string))
}

/*
 * ================ Helper Functions ================
 */

func (s *managementServer) abortWithInternalServerError(ctx context.Context, engine *plugins.Manager, txn storage.Transaction, w http.ResponseWriter, err error) {
	engine.Store.Abort(ctx, txn)
	server.WriteError(w, http.StatusInternalServerError, types.CodeInternal, err)
}

func (s *managementServer) abortWithBadRequest(ctx context.Context, engine *plugins.Manager, txn storage.Transaction, w http.ResponseWriter, err error) {
	engine.Store.Abort(ctx, txn)
	server.WriteError(w, http.StatusBadRequest, types.CodeInvalidParameter, err)
}

func (s *managementServer) loadModules(ctx context.Context, txn storage.Transaction) (map[string]*ast.Module, error) {
	engine := (*s.config.Compiler).GetEngine()

	ids, err := engine.Store.ListPolicies(ctx, txn)
	if err != nil {
		return nil, err
	}

	modules := make(map[string]*ast.Module, len(ids))

	for _, id := range ids {
		bs, err := engine.Store.GetPolicy(ctx, txn, id)
		if err != nil {
			return nil, err
		}

		parsed, err := ast.ParseModule(id, string(bs))
		if err != nil {
			return nil, err
		}

		modules[id] = parsed
	}

	return modules, nil
}

// Migration from github.com/open-policy-agent/opa/server/server.go
func (s *managementServer) prepareV1PatchSlice(root string, ops []types.PatchV1) (result []patchImpl, err error) {
	root = "/" + strings.Trim(root, "/")

	for _, op := range ops {
		impl := patchImpl{value: op.Value}

		// Map patch operation.
		switch op.Op {
		case "add":
			impl.op = storage.AddOp
		case "remove":
			impl.op = storage.RemoveOp
		case "replace":
			impl.op = storage.ReplaceOp
		default:
			return nil, types.BadPatchOperationErr(op.Op)
		}

		// Constructs patch path.
		path := strings.Trim(op.Path, "/")
		if path != "" {
			if root == "/" {
				path = root + path
			} else {
				path = root + "/" + path
			}
		} else {
			path = root
		}

		var ok bool
		impl.path, ok = parsePatchPathEscaped(path)
		if !ok {
			return nil, types.BadPatchPathErr(op.Path)
		}

		result = append(result, impl)
	}

	return result, nil
}

func (s *managementServer) preparePathCheckedTransaction(ctx context.Context, rawPath string, engine *plugins.Manager, w http.ResponseWriter) (storage.Path, storage.Transaction, error) {
	// Parse Path
	path, ok := storage.ParsePathEscaped("/" + strings.Trim(rawPath, "/"))
	if !ok {
		writeBadPath(w, rawPath)
		return nil, nil, errors.Errorf("Error while parsing path")
	}
	// Start transaction
	txn, err := engine.Store.NewTransaction(ctx, storage.WriteParams)
	if err != nil {
		server.WriteError(w, http.StatusBadRequest, types.CodeInternal, err)
		return nil, nil, err
	}
	// Check path scope before start
	if err := s.checkPathScope(ctx, txn, path); err != nil {
		s.abortWithInternalServerError(ctx, engine, txn, w, err)
		return nil, nil, err
	}
	return path, txn, nil
}

func (s *managementServer) checkPathConflictsCommitAndRespond(ctx context.Context, txn storage.Transaction, engine *plugins.Manager, w http.ResponseWriter, path storage.Path) {
	// Check path conflicts
	if err := ast.CheckPathConflicts(engine.GetCompiler(), storage.NonEmpty(ctx, engine.Store, txn)); len(err) > 0 {
		s.abortWithBadRequest(ctx, engine, txn, w, err)
		return
	}
	// Commit the transaction
	if err := engine.Store.Commit(ctx, txn); err != nil {
		s.abortWithInternalServerError(ctx, engine, txn, w, err)
		return
	}
	// Writes result
	logging.LogForComponent("managementServer").Infof("Created Data at path: %s", path.String())
	w.WriteHeader(http.StatusNoContent)
}

// Migration from github.com/open-policy-agent/opa/server/server.go
// parsePatchPathEscaped returns a new path for the given escaped str.
// This is based on storage.ParsePathEscaped so will do URL unescaping of
// the provided str for backwards compatibility, but also handles the
// specific escape strings defined in RFC 6901 (JSON Pointer) because
// that's what's mandated by RFC 6902 (JSON Patch).
func parsePatchPathEscaped(str string) (path storage.Path, ok bool) {
	path, ok = storage.ParsePathEscaped(str)
	if !ok {
		return
	}
	for i := range path {
		// RFC 6902 section 4: "[The "path" member's] value is a string containing
		// a JSON-Pointer value [RFC6901] that references a location within the
		// target document (the "target location") where the operation is performed."
		//
		// RFC 6901 section 3: "Because the characters '~' (%x7E) and '/' (%x2F)
		// have special meanings in JSON Pointer, '~' needs to be encoded as '~0'
		// and '/' needs to be encoded as '~1' when these characters appear in a
		// reference token."

		// RFC 6901 section 4: "Evaluation of each reference token begins by
		// decoding any escaped character sequence.  This is performed by first
		// transforming any occurrence of the sequence '~1' to '/', and then
		// transforming any occurrence of the sequence '~0' to '~'.  By performing
		// the substitutions in this order, an implementation avoids the error of
		// turning '~01' first into '~1' and then into '/', which would be
		// incorrect (the string '~01' correctly becomes '~1' after transformation)."
		path[i] = strings.ReplaceAll(path[i], "~1", "/")
		path[i] = strings.ReplaceAll(path[i], "~0", "~")
	}
	return
}

func (s *managementServer) checkPolicyIDScope(ctx context.Context, txn storage.Transaction, id string) error {
	engine := (*s.config.Compiler).GetEngine()

	bs, err := engine.Store.GetPolicy(ctx, txn, id)
	if err != nil {
		return err
	}

	module, err := ast.ParseModule(id, string(bs))
	if err != nil {
		return err
	}

	return s.checkPolicyPackageScope(ctx, txn, module.Package)
}

func (s *managementServer) checkPolicyPackageScope(ctx context.Context, txn storage.Transaction, pkg *ast.Package) error {
	path, err := pkg.Path.Ptr()
	if err != nil {
		return err
	}

	spath, ok := storage.ParsePathEscaped("/" + path)
	if !ok {
		return types.BadRequestErr("invalid package path: cannot determine scope")
	}

	return s.checkPathScope(ctx, txn, spath)
}

func (s *managementServer) checkPathScope(ctx context.Context, txn storage.Transaction, path storage.Path) error {
	engine := (*s.config.Compiler).GetEngine()

	names, err := bundle.ReadBundleNamesFromStore(ctx, engine.Store, txn)
	if err != nil {
		if !storage.IsNotFound(err) {
			return err
		}
		return nil
	}

	bundleRoots := map[string][]string{}
	for _, name := range names {
		roots, err := bundle.ReadBundleRootsFromStore(ctx, engine.Store, txn, name)
		if err != nil && !storage.IsNotFound(err) {
			return err
		}
		bundleRoots[name] = roots
	}

	spath := strings.Trim(path.String(), "/")
	for name, roots := range bundleRoots {
		for _, root := range roots {
			if root != "" && (strings.HasPrefix(spath, root) || strings.HasPrefix(root, spath)) {
				return types.BadRequestErr(fmt.Sprintf("path %v is owned by bundle %q", spath, name))
			}
		}
	}

	return nil
}

func writeBadPath(w http.ResponseWriter, path string) {
	writer.Error(w, http.StatusBadRequest, types.NewErrorV1(types.CodeInvalidParameter, "bad path: %s", path))
}
