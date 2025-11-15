package cmd

import (
	"context"
	"fmt"
	"math/rand"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/shyamjvs/kube-stress/pkg/client"
	"github.com/spf13/cobra"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/klog/v2"
)

const (
	patchTemplate = `{"metadata": {"annotations": {"kube-stress/test": "%v"}}}`
)

type UpdateConfig struct {
	namespace     string
	pageSize      int
	numClients    int
	qps           float32
	totalDuration time.Duration
}

var (
	updateConfig *UpdateConfig
	updateCmd    *cobra.Command
)

func init() {
	updateConfig = &UpdateConfig{}
	updateCmd = &cobra.Command{
		Use:   "update",
		Short: "Consistently patch pods in a cluster",
		Run: func(cmd *cobra.Command, args []string) {
			if err := updateCommand(); err != nil {
				klog.Errorf("Error executing update command: %v", err)
				os.Exit(1)
			}
		},
	}
	rootCmd.AddCommand(updateCmd)
	updateCmd.Flags().StringVar(&updateConfig.namespace, "namespace", KubeStress, "Namespace to update the objects from (empty value means all namespaces)")
	updateCmd.Flags().IntVar(&updateConfig.pageSize, "page-size", 0, "Number of objects to update in a single page, i.e `limit` param (0 means no pagination)")
	updateCmd.Flags().IntVar(&updateConfig.numClients, "num-clients", 10, "Number of clients to use for spreading the calls")
	updateCmd.Flags().Float32Var(&updateConfig.qps, "qps", 100.0, "QPS to generate for the patch calls")
	updateCmd.Flags().DurationVar(&updateConfig.totalDuration, "total-duration", 60*time.Minute, "Total duration for which to run this command")
}

func updateCommand() error {
	clients := client.CreateKubeClients(client.GetKubeConfig(kubeconfig), updateConfig.numClients)

	// Setup signal handling for the process.
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT)
	ctx, cancel := context.WithCancel(context.Background())
	var once sync.Once
	defer once.Do(cancel)
	go func() {
		for {
			select {
			case sig := <-sigs:
				klog.V(1).Infof("Received a stop signal: %v", sig)
				once.Do(cancel)
			case <-ctx.Done():
				klog.V(1).Info("Cancelled context and exiting program")
				return
			}
		}
	}()

	podList, err := clients[0].CoreV1().Pods(updateConfig.namespace).List(ctx, metav1.ListOptions{Limit: int64(updateConfig.pageSize)})
	if err != nil {
		return fmt.Errorf("can't list objects: %v", err)
	}
	pods := make([]types.NamespacedName, 0, len(podList.Items))
	for _, pod := range podList.Items {
		pods = append(pods, types.NamespacedName{Namespace: pod.Namespace, Name: pod.Name})
	}

	fmt.Println(pods)

	klog.V(1).Infof("Updating pods in namespace '%v' (page size = %v) using %v clients and QPS = %v for %v",
		updateConfig.namespace,
		updateConfig.pageSize,
		updateConfig.numClients,
		updateConfig.qps,
		updateConfig.totalDuration)
	patchObjects(ctx, clients, pods)
	return nil
}

func patchObjects(ctx context.Context, clients []*kubernetes.Clientset, pods []types.NamespacedName) {
	start := time.Now()
	ticker := time.NewTicker(time.Duration(1000000000.0/updateConfig.qps) * time.Nanosecond)
	defer ticker.Stop()

	ri := rand.Intn(len(pods))
	var wg sync.WaitGroup
	for i := 0; time.Since(start) < updateConfig.totalDuration; i++ {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			pod := pods[(ri+i)%len(pods)]
			client := clients[i%len(clients)]
			wg.Add(1)
			go func() {
				defer wg.Done()
				if err := patchOnce(ctx, client, pod); err != nil {
					klog.Errorf("Error seen with update call for %v: %v", pod, err)
				}
			}()
		}
	}

	wg.Wait()
	klog.V(1).Infof("Finished updating objects for a duration of %v", updateConfig.totalDuration)
}

func patchOnce(ctx context.Context, client *kubernetes.Clientset, nsn types.NamespacedName) error {
	patch := fmt.Sprintf(patchTemplate, time.Now().UnixMilli())
	_, err := client.CoreV1().Pods(nsn.Namespace).Patch(ctx, nsn.Name, types.MergePatchType, []byte(patch), metav1.PatchOptions{})
	return err
}
