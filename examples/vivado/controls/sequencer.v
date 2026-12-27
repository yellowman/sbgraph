// Synthetic control for the inferred-signal annotation, not a bit map.
module sequencer(input wire clk, input wire rst, input wire step,
                 input wire skip, output wire done, output wire busy);
  localparam [2:0] IDLE=3'd0, START=3'd1, LOAD=3'd2, SEND=3'd3, ENDING=3'd4;
  reg [2:0] state;
  reg [2:0] next_state;
  always @* begin
    next_state = state;
    case (state)
      IDLE: if (step) next_state = START;
      START: next_state = skip ? SEND : LOAD;
      LOAD: if (step) next_state = SEND;
      SEND: if (step) next_state = ENDING;
      ENDING: next_state = skip ? IDLE : START;
      default: next_state = IDLE;
    endcase
  end
  always @(posedge clk) begin
    if (rst)
      state <= IDLE;
    else
      state <= next_state;
  end
  assign done = state == ENDING;
  assign busy = state == LOAD || state == SEND;
endmodule
