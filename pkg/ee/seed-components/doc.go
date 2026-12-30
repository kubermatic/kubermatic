//go:build ee

/*
                  Kubermatic Enterprise Read-Only License
                         Version 1.0 ("KERO-1.0”)
                     Copyright © 2026 Kubermatic GmbH

   1.	You may only view, read and display for studying purposes the source
      code of the software licensed under this license, and, to the extent
      explicitly provided under this license, the binary code.
   2.	Any use of the software which exceeds the foregoing right, including,
      without limitation, its execution, compilation, copying, modification
      and distribution, is expressly prohibited.
   3.	THE SOFTWARE IS PROVIDED “AS IS”, WITHOUT WARRANTY OF ANY KIND,
      EXPRESS OR IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF
      MERCHANTABILITY, FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT.
      IN NO EVENT SHALL THE AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY
      CLAIM, DAMAGES OR OTHER LIABILITY, WHETHER IN AN ACTION OF CONTRACT,
      TORT OR OTHERWISE, ARISING FROM, OUT OF OR IN CONNECTION WITH THE
      SOFTWARE OR THE USE OR OTHER DEALINGS IN THE SOFTWARE.

   END OF TERMS AND CONDITIONS
*/

// Package seedcomponents contains a controller that installs, upgrades and removes components on Seed
// clusters. It reads the settings from the Seed and from Secrets on the master cluster, renders a Helm
// chart from the KKP image and applies the result on the Seed cluster. It never uses the copy of the Seed
// on the Seed cluster.
//
// Keep charts under charts/ so the operator image includes them in /opt/charts.
// To retire a component, make Enabled return false and keep the component registered
// until all Seeds finish cleanup. Cleanup needs its Busy check and retention rules.
// If KKP loses access to a Seed during deletion, restore its kubeconfig and API access.
// Removing the finalizer by hand can leave workloads, credentials and privileges behind.
package seedcomponents
