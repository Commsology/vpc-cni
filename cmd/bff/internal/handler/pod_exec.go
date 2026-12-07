package handler

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/httpstream"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"
	utilexec "k8s.io/client-go/util/exec"
)

// NewPodExecutor returns an executor that uses the pods/exec subresource with
// the given (the BFF's own) credentials. It tries WebSockets and falls back to
// SPDY, as kubectl does.
func NewPodExecutor(cfg *rest.Config, k8s kubernetes.Interface) PodExecutor {
	return &remoteExecutor{cfg: cfg, k8s: k8s}
}

type remoteExecutor struct {
	cfg *rest.Config
	k8s kubernetes.Interface
}

func (e *remoteExecutor) Exec(ctx context.Context, namespace, pod, container string, command []string) (string, string, int, error) {
	req := e.k8s.CoreV1().RESTClient().Post().Resource("pods").Namespace(namespace).Name(pod).SubResource("exec").
		VersionedParams(&corev1.PodExecOptions{Container: container, Command: command, Stdout: true, Stderr: true}, scheme.ParameterCodec)
	spdy, err := remotecommand.NewSPDYExecutor(e.cfg, http.MethodPost, req.URL())
	if err != nil {
		return "", "", 0, err
	}
	ws, err := remotecommand.NewWebSocketExecutor(e.cfg, http.MethodGet, req.URL().String())
	if err != nil {
		return "", "", 0, err
	}
	exec, err := remotecommand.NewFallbackExecutor(ws, spdy, httpstream.IsUpgradeFailure)
	if err != nil {
		return "", "", 0, err
	}
	var out, errOut bytes.Buffer
	err = exec.StreamWithContext(ctx, remotecommand.StreamOptions{Stdout: &out, Stderr: &errOut})
	var coded utilexec.CodeExitError
	var exitErr utilexec.ExitError
	switch {
	case err == nil:
		return out.String(), errOut.String(), 0, nil
	case errors.As(err, &coded):
		return out.String(), errOut.String(), coded.Code, nil
	case errors.As(err, &exitErr):
		return out.String(), errOut.String(), exitErr.ExitStatus(), nil
	}
	return out.String(), errOut.String(), 0, fmt.Errorf("exec in %s/%s: %w", namespace, pod, err)
}
