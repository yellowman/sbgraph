// Small source map for the synthetic timing report. No device primitives.
module request_stage (
  input  logic       clk,
  input  logic [1:0] request_i,
  output logic [1:0] request_q
);
  always_ff @(posedge clk)
    request_q <= request_i;
endmodule

module word_bank (
  input  logic       clk,
  input  logic       request_i,
  input  logic       permit_i,
  input  logic [7:0] data_i,
  output logic [7:0] word_q
);
  logic permit_q;
  always_ff @(posedge clk) begin
    permit_q <= permit_i;
    if (request_i && permit_q)
      word_q <= data_i;
  end
endmodule

module demo_top (
  input  logic        clk,
  input  logic [1:0]  request_i,
  input  logic [1:0]  permit_i,
  input  logic [7:0]  data_i,
  output wire  [15:0] words_o
);
  wire [1:0] requests;
  request_stage u_stage (.clk(clk), .request_i(request_i), .request_q(requests));
  for (genvar i = 0; i < 2; i++) begin : g_bank
    word_bank u_bank (
      .clk(clk), .request_i(requests[i]), .permit_i(permit_i[i]),
      .data_i(data_i), .word_q(words_o[i*8 +: 8])
    );
  end
endmodule
