package mail

import (
	"bytes"
	"context"
	"errors"
	netmail "net/mail"
	"os/exec"
	"time"
)

const (
	transportSMTP     = "smtp"
	transportMailgun  = "mailgun"
	transportPostmark = "postmark"
	transportMandrill = "mandrill"
	transportSendmail = "sendmail"
	transportLog      = "log"
)

func invalidMessage() *SendError {
	return &SendError{Stage: StageData, Detail: "A sender, recipient or mail header is invalid."}
}

func (d *Delivery) sendRendered(ctx context.Context, cfg Config, c *Claimed, from netmail.Address, rendered Rendered) error {
	switch cfg.transport {
	case transportMailgun, transportPostmark, transportMandrill:
		if err := validateMessage(from, c.Recipient, rendered); err != nil {
			return err
		}
		return d.sendProvider(ctx, cfg, from, c.Recipient, rendered)
	}

	msg, err := Compose(from, c.Recipient, rendered, d.now())
	if err != nil {
		return err
	}
	switch cfg.transport {
	case "", transportSMTP:
		return d.Transport.Send(ctx, cfg, c.Recipient, msg)
	case transportSendmail:
		return d.sendLocal(ctx, c.Recipient, msg)
	case transportLog:
		// The message includes account links and other private data. Log
		// only the metadata, even for an auth mail (S-13).
		d.logger().InfoContext(ctx, "Mail delivery recorded", "template", c.Template, "locale", c.Locale,
			"transport", transportLog, "message_size", len(msg), "result", "logged")
		return nil
	default:
		return failure(StageConnect, "Unsupported mail transport.")
	}
}

func (d *Delivery) sendLocal(ctx context.Context, to string, msg []byte) error {
	ctx, cancel := context.WithTimeout(ctx, MessageTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/sbin/sendmail", "-i", "--")
	// sendRendered validates the recipient before it reaches the argument list.
	cmd.Args = append(cmd.Args, to)
	cmd.Stdin = bytes.NewReader(msg)
	cmd.WaitDelay = time.Second
	var err error
	if d.sendmailRun != nil {
		err = d.sendmailRun(cmd)
	} else {
		err = cmd.Run()
	}
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return &SendError{Stage: StageData, Retry: true, Detail: "The sendmail submission was interrupted."}
	}
	if _, ok := errors.AsType[*exec.ExitError](err); ok {
		return &SendError{Stage: StageData, Retry: true, Detail: "The sendmail executable rejected the message."}
	}
	return failure(StageConnect, "The sendmail executable could not be run.")
}
