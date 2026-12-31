"use client";

import {
  Typography,
  Button,
  Dialog,
  DialogTitle,
  DialogContent,
  DialogActions,
  IconButton,
  Tooltip,
} from "@mui/material";
import { Fragment, useState } from "react";
import CloseIcon from "@mui/icons-material/CloseOutlined";

export function TaskCloseIconButton(props: {
  onConfirmedClosed: () => void;
  taskId: string;
}) {
  const { onConfirmedClosed, taskId } = props;
  const [showDialog, setShowDialog] = useState<boolean>(false);
  return (
    <Fragment>
      <Tooltip title="Hide this query from the page">
        <IconButton
          onClick={() => {
            setShowDialog(true);
          }}
        >
          <CloseIcon />
        </IconButton>
      </Tooltip>
      <Dialog open={showDialog} onClose={() => setShowDialog(false)}>
        <DialogTitle>Hide Query</DialogTitle>
        <DialogContent>
          <Typography>
            Hide query #{taskId} from this page? This does not delete remote data.
          </Typography>
        </DialogContent>
        <DialogActions>
          <Button onClick={() => setShowDialog(false)}>Cancel</Button>
          <Button onClick={onConfirmedClosed}>Hide</Button>
        </DialogActions>
      </Dialog>
    </Fragment>
  );
}
