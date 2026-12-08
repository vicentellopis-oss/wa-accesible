// Local patch for WhatsApp Accesible (MPL-2.0, same license as whatsmeow).
// Lets the caller choose the recipients of one status broadcast instead of
// always using the account's saved status privacy setting.

package whatsmeow

import (
	"sync"

	"go.mau.fi/whatsmeow/types"
)

var statusRecipients sync.Map // *Client -> []types.JID

// SetStatusRecipients overrides who receives status broadcasts sent by this client.
// Pass nil to go back to the account's own status privacy setting.
func (cli *Client) SetStatusRecipients(list []types.JID) {
	if list == nil {
		statusRecipients.Delete(cli)
		return
	}
	statusRecipients.Store(cli, append([]types.JID(nil), list...))
}
